package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// CreateNote commits the note, its restricted activity and its receipt together.
// This rehearsal uses immutable project membership and policy during a submission.
func (r *IssueReader) CreateNote(ctx context.Context, actor string, draft issues.NoteDraft) (issues.NoteCreation, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) {
		return issues.NoteCreation{}, issues.ErrIssueUnavailable
	}
	draft, err := draft.Normalize()
	if err != nil {
		return issues.NoteCreation{}, err
	}
	fingerprint := sha256.Sum256([]byte(draft.Visibility + "\x00" + draft.Body))
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteCreation{}, err
	}
	defer rollbackNoteWrite(tx)

	scope, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteCreation{}, err
	}
	if err := scope.authorize(draft.Visibility); err != nil {
		return issues.NoteCreation{}, err
	}

	result := issues.NoteCreation{ProjectID: scope.projectID}
	var previous []byte
	err = tx.QueryRow(ctx, `SELECT note_id::text, fingerprint FROM issue_rehearsal_note_receipts
		WHERE actor_id=$1 AND issue_id=$2::uuid AND submission_key=$3`, actor, draft.IssueID, draft.SubmissionKey).
		Scan(&result.ID, &previous)
	if err == nil {
		if !bytes.Equal(previous, fingerprint[:]) {
			return issues.NoteCreation{}, issues.ErrNoteConflict
		}
		result.Replayed = true
		if err := tx.Commit(ctx); err != nil {
			return issues.NoteCreation{}, err
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteCreation{}, err
	}
	if noteStatusReadOnly(scope.status, *scope.role, scope.readonlyOverride) {
		return issues.NoteCreation{}, issues.ErrNoteReadOnly
	}

	var created time.Time
	err = tx.QueryRow(ctx, `INSERT INTO issue_notes (issue_id, author_id, note, visibility, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, $4, statement_timestamp(), statement_timestamp()) RETURNING id::text, created_at`,
		draft.IssueID, actor, draft.Body, draft.Visibility).Scan(&result.ID, &created)
	if err != nil {
		return issues.NoteCreation{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_note_activity (note_id, issue_id, actor_id, event_type, created_at)
		VALUES ($1::uuid, $2::uuid, $3, 'note_added', $4)`, result.ID, draft.IssueID, actor, created); err != nil {
		return issues.NoteCreation{}, err
	}
	if err := touchNoteIssue(ctx, tx, draft.IssueID, created); err != nil {
		return issues.NoteCreation{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_note_receipts (actor_id, issue_id, submission_key, fingerprint, note_id)
		VALUES ($1, $2::uuid, $3, $4, $5::uuid)`, actor, draft.IssueID, draft.SubmissionKey, fingerprint[:], result.ID); err != nil {
		return issues.NoteCreation{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteCreation{}, err
	}
	return result, nil
}

type noteIssueScope struct {
	projectID        string
	status           string
	role             *projects.Role
	addThreshold     projects.Role
	privateThreshold projects.Role
	readonlyOverride projects.Role
}

func (s noteIssueScope) authorize(visibility string) error {
	if s.role == nil || !s.role.Valid() || !s.addThreshold.Valid() || !s.privateThreshold.Valid() ||
		!s.readonlyOverride.Valid() || *s.role < s.addThreshold || (visibility == "private" && *s.role < s.privateThreshold) {
		return issues.ErrNoteForbidden
	}
	return nil
}

// Check scope before taking a lock, then read the current authorized row in a new
// ReadCommitted statement after any concurrent parent update has finished.
func (r *IssueReader) lockAuthorizedNoteIssue(ctx context.Context, tx pgx.Tx, actor, issueID string) (string, []any, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return "", nil, err
	}
	args = append(args, issueID)
	var lockedID string
	err = tx.QueryRow(ctx, cte+`SELECT parent.id::text FROM issues parent
		JOIN authorized_issues visible ON visible.id=parent.id
		WHERE parent.id=$4::uuid FOR UPDATE OF parent`, args...).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, issues.ErrIssueUnavailable
	}
	if err != nil {
		return "", nil, err
	}

	return cte, args, nil
}

func (r *IssueReader) lockNoteIssue(ctx context.Context, tx pgx.Tx, actor, issueID string) (noteIssueScope, error) {
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, issueID)
	if err != nil {
		return noteIssueScope{}, err
	}

	var scope noteIssueScope
	err = tx.QueryRow(ctx, cte+`SELECT i.project_id::text, i.status, i.read_role,
		COALESCE(policy.add_threshold, 25), COALESCE(policy.private_threshold, 25), COALESCE(policy.readonly_override, 70)
		FROM authorized_issues i LEFT JOIN issue_rehearsal_note_policy policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid`, args...).Scan(&scope.projectID, &scope.status, &scope.role,
		&scope.addThreshold, &scope.privateThreshold, &scope.readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return noteIssueScope{}, issues.ErrIssueUnavailable
	}
	return scope, err
}

func rollbackNoteWrite(tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

func noteStatusReadOnly(status string, role, override projects.Role) bool {
	return (status == "resolved" || status == "closed") && role < override
}

func touchNoteIssue(ctx context.Context, tx pgx.Tx, issueID string, modified time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE issues SET updated_at=GREATEST(updated_at, $2::timestamptz) WHERE id=$1::uuid`,
		issueID, modified)
	return err
}
