package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

const selectNoteDeletePolicy = `
	COALESCE(policy.owner_delete_threshold, 55), COALESCE(policy.other_delete_threshold, 55),
	COALESCE(policy.readonly_override, 70)`

func (r *IssueReader) ReadNoteDelete(ctx context.Context, actor, issueID, noteID string) (issues.NoteDeleteState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteDeleteState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	state, err := readDeletableNote(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	return state, tx.Commit(ctx)
}

func readDeletableNote(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteDeleteState, error) {
	var state issues.NoteDeleteState
	var policy noteEditPolicy
	var author string
	err := tx.QueryRow(ctx, cte+`SELECT i.project_id::text, current_note.version,
		visible.author_id, i.status, i.read_role, `+selectNoteDeletePolicy+`
		FROM authorized_issues i
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		CROSS JOIN LATERAL (`+VisibleIssueNotes+`) visible
		JOIN issue_notes current_note ON current_note.id=visible.id
		WHERE i.id=$4::uuid AND visible.id=$5::uuid`, args...).Scan(
		&state.ProjectID, &state.Version, &author, &policy.status, &policy.role,
		&policy.owner, &policy.other, &policy.override)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteDeleteState{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	return state, policy.authorize(author == actor)
}

// Epic 945 S5: retire the note, remove its exact linked files and record the
// actor under the owning issue lock, all in one transaction.
func (r *IssueReader) DeleteNote(ctx context.Context, actor string, draft issues.NoteDeleteDraft) (issues.NoteDeleteState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.NoteID) {
		return issues.NoteDeleteState{}, issues.ErrIssueUnavailable
	}
	if draft.Version < 1 {
		return issues.NoteDeleteState{}, issues.ErrInvalidNote
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	defer rollbackNoteTransaction(tx)
	_, cte, args, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	state, err := readDeletableNote(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	if state.Version != draft.Version {
		return issues.NoteDeleteState{}, issues.ErrNoteStale
	}

	var retiredAt time.Time
	err = tx.QueryRow(ctx, `UPDATE issue_notes
		SET note='', retired_at=clock_timestamp(), version=version+1
		WHERE issue_id=$1::uuid AND id=$2::uuid AND version=$3 AND retired_at IS NULL
		RETURNING version, retired_at`, draft.IssueID, draft.NoteID, draft.Version).Scan(&state.Version, &retiredAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteDeleteState{}, issues.ErrNoteStale
	}
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_attachments
		WHERE issue_id=$1::uuid AND note_id=$2::uuid`, draft.IssueID, draft.NoteID); err != nil {
		return issues.NoteDeleteState{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_activity (issue_id,note_id,actor_id,event_type,created_at)
		VALUES ($1::uuid,$2::uuid,$3,'note_deleted',$4)`, draft.IssueID, draft.NoteID, actor, retiredAt); err != nil {
		return issues.NoteDeleteState{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE issues
		SET updated_at=GREATEST(updated_at + interval '1 microsecond', $2::timestamptz)
		WHERE id=$1::uuid`, draft.IssueID, retiredAt); err != nil {
		return issues.NoteDeleteState{}, err
	}
	return state, tx.Commit(ctx)
}
