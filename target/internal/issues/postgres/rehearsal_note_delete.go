package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// ReadNoteDelete provides a version to an authorized confirmation view.
func (r *IssueReader) ReadNoteDelete(ctx context.Context, actor, issueID, noteID string) (issues.NoteDeleteState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteDeleteState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	state, _, err := readDeletableNote(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteDeleteState{}, err
	}
	return state, nil
}

// DeleteNote removes the visible note and its own files in the same transaction.
func (r *IssueReader) DeleteNote(ctx context.Context, actor string, draft issues.NoteDeleteDraft) (issues.NoteDeleteState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.NoteID) {
		return issues.NoteDeleteState{}, issues.ErrIssueUnavailable
	}
	if err := draft.Validate(); err != nil {
		return issues.NoteDeleteState{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	state, visibility, err := readDeletableNote(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteDeleteState{}, err
	}
	if state.Version != draft.ExpectedVersion {
		return issues.NoteDeleteState{}, issues.ErrNoteStale
	}
	if err := writeNoteDeletion(ctx, tx, actor, visibility, &state); err != nil {
		return issues.NoteDeleteState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteDeleteState{}, err
	}
	return state, nil
}

func readDeletableNote(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteDeleteState, string, error) {
	var state issues.NoteDeleteState
	var author, status, visibility string
	var role *projects.Role
	var ownerThreshold, otherThreshold, readonlyOverride projects.Role
	err := tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, selected.id::text, selected.note_version, selected.visibility,
			selected.author_id, i.status, i.read_role, COALESCE(policy.owner_delete_threshold, 55),
			COALESCE(policy.delete_threshold, 55), COALESCE(policy.readonly_override, 70)`+visibleNoteActionSource, args...).Scan(
		&state.IssueID, &state.ProjectID, &state.NoteID, &state.Version, &visibility, &author, &status, &role,
		&ownerThreshold, &otherThreshold, &readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteDeleteState{}, "", issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteDeleteState{}, "", err
	}
	threshold := otherThreshold
	if author == actor {
		threshold = ownerThreshold
	}
	if role == nil || !role.Valid() || !threshold.Valid() || !readonlyOverride.Valid() || *role < threshold {
		return issues.NoteDeleteState{}, "", issues.ErrNoteForbidden
	}
	if noteStatusReadOnly(status, *role, readonlyOverride) {
		return issues.NoteDeleteState{}, "", issues.ErrNoteReadOnly
	}
	return state, visibility, nil
}

func writeNoteDeletion(ctx context.Context, tx pgx.Tx, actor, visibility string, state *issues.NoteDeleteState) error {
	var version int64
	var deletedAt time.Time
	err := tx.QueryRow(ctx, `UPDATE issue_notes SET note='', visibility='deleted', note_version=note_version+1
		WHERE issue_id=$1::uuid AND id=$2::uuid AND note_version=$3
		RETURNING note_version, statement_timestamp()`, state.IssueID, state.NoteID, state.Version).Scan(&version, &deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.ErrNoteStale
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_rehearsal_source_attachments alias
		USING issue_rehearsal_attachments file
		WHERE alias.attachment_id=file.id AND file.issue_id=$1::uuid AND file.note_id=$2::uuid`,
		state.IssueID, state.NoteID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_rehearsal_attachments WHERE issue_id=$1::uuid AND note_id=$2::uuid`,
		state.IssueID, state.NoteID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_note_deletions
		(note_id, issue_id, version, actor_id, previous_visibility, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6)`,
		state.NoteID, state.IssueID, version, actor, visibility, deletedAt); err != nil {
		return err
	}
	if err := touchNoteIssue(ctx, tx, state.IssueID, deletedAt); err != nil {
		return err
	}
	state.Version = version
	return nil
}
