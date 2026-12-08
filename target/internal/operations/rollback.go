package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RollbackBaseline holds canonical table digests captured at cutover freeze T0
// for non-timestamped policy/role/filter tables and token ID sets.
type RollbackBaseline struct {
	ProjectMembersDigest          string `json:"project_members_digest"`
	ProjectActorRolesDigest       string `json:"project_actor_roles_digest"`
	WorkspaceNamedFiltersDigest   string `json:"workspace_named_filters_digest"`
	WorkspaceWorkingFiltersDigest string `json:"workspace_working_filters_digest"`
	APITokensDigest               string `json:"api_tokens_digest"`
}

type RollbackIssueRecord struct {
	IssueID        string `json:"issue_id"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

type RollbackReport struct {
	ZeroWrites            bool                  `json:"zero_writes"`
	PostFreezeCounts      map[string]int        `json:"post_freeze_counts"`
	IssueRecords          []RollbackIssueRecord `json:"issue_records,omitempty"`
	UnsupportedOperations []string              `json:"unsupported_operations,omitempty"`
}

// CaptureRollbackBaseline computes the canonical digests of non-timestamped
// tables and api_tokens inside one RepeatableRead ReadOnly snapshot.
func CaptureRollbackBaseline(ctx context.Context, pool *pgxpool.Pool) (RollbackBaseline, error) {
	var b RollbackBaseline
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return b, err
	}
	defer tx.Rollback(ctx)

	if b.ProjectMembersDigest, err = queryDigest(ctx, tx, `SELECT project_id::text || ':' || actor_id || ':' || COALESCE(role_level::text,'') FROM project_members ORDER BY project_id, actor_id`); err != nil {
		return b, err
	}
	if b.ProjectActorRolesDigest, err = queryDigest(ctx, tx, `SELECT actor_id || ':' || role_level::text FROM project_actor_roles ORDER BY actor_id`); err != nil {
		return b, err
	}
	if b.WorkspaceNamedFiltersDigest, err = queryDigest(ctx, tx, `SELECT id::text || ':' || owner_id || ':' || scope || ':' || name || ':' || is_public::text FROM workspace_named_filters ORDER BY id`); err != nil {
		return b, err
	}
	if b.WorkspaceWorkingFiltersDigest, err = queryDigest(ctx, tx, `SELECT actor_id || ':' || scope || ':' || filter::text FROM workspace_working_filters ORDER BY actor_id, scope`); err != nil {
		return b, err
	}
	if b.APITokensDigest, err = queryDigest(ctx, tx, `SELECT id::text FROM api_tokens ORDER BY id`); err != nil {
		return b, err
	}
	return b, nil
}

// RollbackInventory inspects all timestamped runtime mutation tables (>= since)
// and compares non-timestamped tables against baseline in one RepeatableRead
// ReadOnly PostgreSQL snapshot (Epic 979).
func RollbackInventory(ctx context.Context, pool *pgxpool.Pool, since time.Time, baseline RollbackBaseline) (RollbackReport, error) {
	rep := RollbackReport{PostFreezeCounts: make(map[string]int)}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return rep, err
	}
	defer tx.Rollback(ctx)

	countQueries := []struct {
		name string
		sql  string
	}{
		{"issues", `SELECT count(*) FROM issues WHERE created_at >= $1 OR updated_at >= $1`},
		{"issue_history", `SELECT count(*) FROM issue_history WHERE created_at >= $1`},
		{"issue_submission_receipts", `SELECT count(*) FROM issue_submission_receipts r JOIN issues i ON i.id=r.issue_id WHERE i.created_at >= $1`},
		{"issue_notes", `SELECT count(*) FROM issue_notes WHERE created_at >= $1 OR edited_at >= $1 OR retired_at >= $1`},
		{"issue_note_revisions", `SELECT count(*) FROM issue_note_revisions WHERE created_at >= $1`},
		{"issue_note_activity", `SELECT count(*) FROM issue_note_activity WHERE created_at >= $1`},
		{"issue_note_receipts", `SELECT count(*) FROM issue_note_receipts r JOIN issue_notes n ON n.id=r.note_id WHERE n.created_at >= $1`},
		{"issue_attachments", `SELECT count(*) FROM issue_attachments a JOIN issue_attachment_activity act ON act.issue_id=a.issue_id WHERE act.created_at >= $1`},
		{"issue_attachment_upload_receipts", `SELECT count(*) FROM issue_attachment_upload_receipts r JOIN issue_attachment_activity act ON act.issue_id=r.issue_id WHERE act.created_at >= $1`},
		{"issue_attachment_activity", `SELECT count(*) FROM issue_attachment_activity WHERE created_at >= $1`},
		{"api_tokens", `SELECT count(*) FROM api_tokens WHERE created_at >= $1`},
	}

	totalTimestamped := 0
	for _, q := range countQueries {
		var c int
		if err := tx.QueryRow(ctx, q.sql, since).Scan(&c); err != nil {
			return rep, err
		}
		rep.PostFreezeCounts[q.name] = c
		totalTimestamped += c
	}

	rows, err := tx.Query(ctx, `
		SELECT i.id::text, COALESCE(r.submission_key, '')
		FROM issues i
		LEFT JOIN issue_submission_receipts r ON r.issue_id = i.id
		WHERE i.created_at >= $1 OR i.updated_at >= $1
		ORDER BY i.id ASC`, since)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var rec RollbackIssueRecord
		if err := rows.Scan(&rec.IssueID, &rec.IdempotencyKey); err != nil {
			rows.Close()
			return rep, err
		}
		rep.IssueRecords = append(rep.IssueRecords, rec)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return rep, err
	}
	rows.Close()

	// Compare baseline digests for non-timestamped / deletion-sensitive tables.
	var cur RollbackBaseline
	if cur.ProjectMembersDigest, err = queryDigest(ctx, tx, `SELECT project_id::text || ':' || actor_id || ':' || COALESCE(role_level::text,'') FROM project_members ORDER BY project_id, actor_id`); err != nil {
		return rep, err
	}
	if cur.ProjectActorRolesDigest, err = queryDigest(ctx, tx, `SELECT actor_id || ':' || role_level::text FROM project_actor_roles ORDER BY actor_id`); err != nil {
		return rep, err
	}
	if cur.WorkspaceNamedFiltersDigest, err = queryDigest(ctx, tx, `SELECT id::text || ':' || owner_id || ':' || scope || ':' || name || ':' || is_public::text FROM workspace_named_filters ORDER BY id`); err != nil {
		return rep, err
	}
	if cur.WorkspaceWorkingFiltersDigest, err = queryDigest(ctx, tx, `SELECT actor_id || ':' || scope || ':' || filter::text FROM workspace_working_filters ORDER BY actor_id, scope`); err != nil {
		return rep, err
	}
	if cur.APITokensDigest, err = queryDigest(ctx, tx, `SELECT id::text FROM api_tokens ORDER BY id`); err != nil {
		return rep, err
	}

	if cur.ProjectMembersDigest != baseline.ProjectMembersDigest {
		rep.UnsupportedOperations = append(rep.UnsupportedOperations, "project_members_changed")
	}
	if cur.ProjectActorRolesDigest != baseline.ProjectActorRolesDigest {
		rep.UnsupportedOperations = append(rep.UnsupportedOperations, "project_actor_roles_changed")
	}
	if cur.WorkspaceNamedFiltersDigest != baseline.WorkspaceNamedFiltersDigest {
		rep.UnsupportedOperations = append(rep.UnsupportedOperations, "workspace_named_filters_changed")
	}
	if cur.WorkspaceWorkingFiltersDigest != baseline.WorkspaceWorkingFiltersDigest {
		rep.UnsupportedOperations = append(rep.UnsupportedOperations, "workspace_working_filters_changed")
	}
	if cur.APITokensDigest != baseline.APITokensDigest {
		rep.UnsupportedOperations = append(rep.UnsupportedOperations, "api_tokens_changed")
	}

	rep.ZeroWrites = totalTimestamped == 0 && len(rep.UnsupportedOperations) == 0
	return rep, nil
}

func queryDigest(ctx context.Context, tx pgx.Tx, query string) (string, error) {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return "", err
		}
		lines = append(lines, s)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	raw, _ := json.Marshal(lines)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
