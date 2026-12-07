package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

type transactionStarter interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type Store struct {
	db transactionStarter
}

func New(db transactionStarter) *Store { return &Store{db: db} }

// SaveReport serializes retries for one actor/project/key, then writes issue, history and receipt together.
// SR-322-0
func (s *Store) SaveReport(ctx context.Context, actor, submissionKey string, report issues.Report, initial issues.InitialState) (string, error) {
	key, err := json.Marshal([3]string{actor, report.Project, submissionKey})
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	lock := sha256.Sum256(key)
	fingerprint := sha256.Sum256(encoded)
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(binary.BigEndian.Uint64(lock[:8]))); err != nil {
		return "", err
	}
	var id string
	var previous []byte
	err = tx.QueryRow(ctx, `
		SELECT issue_id::text, fingerprint
		FROM issue_submission_receipts
		WHERE actor_id=$1 AND project_id=$2 AND submission_key=$3
	`, actor, report.Project, submissionKey).Scan(&id, &previous)
	if err == nil {
		if !bytes.Equal(previous, fingerprint[:]) {
			return "", issues.ErrSubmissionConflict
		}
		return id, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO issues (
			project_id, category_id, reporter_id, summary, description, steps, additional_information,
			status, resolution, visibility
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		RETURNING id::text
	`, report.Project, report.Category, actor, report.Summary, report.Description, report.Steps, report.Additional,
		initial.Status, initial.Resolution, initial.Visibility).Scan(&id)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1,$2,'issue_created')
	`, id, actor); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO issue_submission_receipts (actor_id, project_id, submission_key, fingerprint, issue_id)
		VALUES ($1,$2,$3,$4,$5)
	`, actor, report.Project, submissionKey, fingerprint[:], id); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}
