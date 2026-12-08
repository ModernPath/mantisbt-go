package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrTamperedCheckpoint = errors.New("cutover delta checkpoint digest mismatch")

type DeltaAction string

const (
	DeltaDelete DeltaAction = "delete"
	DeltaUpdate DeltaAction = "update"
	DeltaInsert DeltaAction = "insert"
)

type DeltaOp struct {
	Action    DeltaAction `json:"action"`
	Group     string      `json:"group"`
	SourceKey string      `json:"source_key"`
	TargetID  string      `json:"target_id"`
	Summary   string      `json:"summary,omitempty"`
}

// DeltaPorts extends migration.Ports with cutover delete and update operations
// wired in cmd/mantis/import.go (Epic 977, EC-1).
type DeltaPorts interface {
	Ports
	DeleteEntity(ctx context.Context, tx pgx.Tx, group, targetID string) error
	UpdateEntity(ctx context.Context, tx pgx.Tx, op DeltaOp) error
}

// ApplyDelta executes a cutover final-delta operation list in dependency order
// (deletes first, then updates, then inserts), recording SHA-256 operation and
// cursor digests in migration_checkpoints (0016_cutover_delta_checkpoints.sql).
func ApplyDelta(ctx context.Context, pool *pgxpool.Pool, ports DeltaPorts, runID string, ops []DeltaOp) (int, error) {
	ordered := orderDeltaOps(ops)
	opsRaw, _ := json.Marshal(ordered)
	opSum := sha256.Sum256(opsRaw)
	opDigest := hex.EncodeToString(opSum[:])

	// Check existing checkpoint for resume & tamper detection.
	startSeq := 0
	var prevOpDigest, prevCursorDigest string
	var maxSeq int
	err := pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(sequence), 0) FROM migration_checkpoints WHERE run_id=$1::uuid`, runID).Scan(&maxSeq)
	if err != nil {
		return 0, err
	}
	if maxSeq > 0 {
		err = pool.QueryRow(ctx, `
			SELECT operation_digest, cursor_digest FROM migration_checkpoints WHERE run_id=$1::uuid AND sequence=$2`, runID, maxSeq).
			Scan(&prevOpDigest, &prevCursorDigest)
		if err != nil {
			return 0, err
		}
		if prevOpDigest != opDigest || prevCursorDigest != cursorDigest(runID, maxSeq, opDigest) {
			return 0, ErrTamperedCheckpoint
		}
		startSeq = maxSeq
	}

	applied := 0
	for i := startSeq; i < len(ordered); i++ {
		op := ordered[i]
		seq := i + 1
		tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			return applied, err
		}
		var opErr error
		switch op.Action {
		case DeltaDelete:
			opErr = ports.DeleteEntity(ctx, tx, op.Group, op.TargetID)
		case DeltaUpdate:
			opErr = ports.UpdateEntity(ctx, tx, op)
		case DeltaInsert:
			// Insert operations in delta reuse UpdateEntity/Insert ports via TargetID/Summary.
			opErr = ports.UpdateEntity(ctx, tx, op)
		default:
			opErr = fmt.Errorf("unknown delta action %q", op.Action)
		}
		if opErr != nil {
			_ = tx.Rollback(ctx)
			return applied, opErr
		}
		cDig := cursorDigest(runID, seq, opDigest)
		if _, err := tx.Exec(ctx, `
			INSERT INTO migration_checkpoints (run_id, sequence, entity_group, last_source_key, committed_at, operation_digest, cursor_digest)
			VALUES ($1::uuid, $2, $3, $4, now(), $5, $6)`,
			runID, seq, op.Group, op.SourceKey, opDigest, cDig); err != nil {
			_ = tx.Rollback(ctx)
			return applied, err
		}
		if err := tx.Commit(ctx); err != nil {
			return applied, err
		}
		applied++
	}
	return applied, nil
}

func cursorDigest(runID string, seq int, opDigest string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", runID, seq, opDigest)))
	return hex.EncodeToString(sum[:])
}

func orderDeltaOps(ops []DeltaOp) []DeltaOp {
	var deletes, updates, inserts []DeltaOp
	for _, op := range ops {
		switch op.Action {
		case DeltaDelete:
			deletes = append(deletes, op)
		case DeltaUpdate:
			updates = append(updates, op)
		case DeltaInsert:
			inserts = append(inserts, op)
		default:
			updates = append(updates, op)
		}
	}
	out := make([]DeltaOp, 0, len(ops))
	out = append(out, deletes...)
	out = append(out, updates...)
	out = append(out, inserts...)
	return out
}

type DriftReport struct {
	Clean  bool           `json:"clean"`
	Counts map[string]int `json:"counts"`
}

// ProbeDrift checks all timestamped runtime mutation tables for any commit
// at or after since inside a single RepeatableRead ReadOnly snapshot (Epic 977).
func ProbeDrift(ctx context.Context, pool *pgxpool.Pool, since time.Time) (DriftReport, error) {
	rep := DriftReport{Counts: make(map[string]int)}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(ctx)

	queries := []struct {
		name string
		sql  string
	}{
		{"issues", `SELECT count(*) FROM issues WHERE created_at >= $1 OR updated_at >= $1`},
		{"issue_history", `SELECT count(*) FROM issue_history WHERE created_at >= $1`},
		{"issue_notes", `SELECT count(*) FROM issue_notes WHERE created_at >= $1 OR edited_at >= $1 OR retired_at >= $1`},
		{"issue_note_activity", `SELECT count(*) FROM issue_note_activity WHERE created_at >= $1`},
		{"issue_attachment_activity", `SELECT count(*) FROM issue_attachment_activity WHERE created_at >= $1`},
		{"api_tokens", `SELECT count(*) FROM api_tokens WHERE created_at >= $1`},
	}
	total := 0
	for _, q := range queries {
		var c int
		if err := tx.QueryRow(ctx, q.sql, since).Scan(&c); err != nil {
			return rep, err
		}
		rep.Counts[q.name] = c
		total += c
	}
	rep.Clean = total == 0
	return rep, nil
}
