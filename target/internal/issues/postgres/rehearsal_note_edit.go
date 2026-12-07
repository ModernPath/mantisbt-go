package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const visibleNoteActionSource = `
		FROM authorized_issues i
		JOIN issue_notes selected ON selected.issue_id=i.id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_rehearsal_note_policy policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid AND selected.id=$5::uuid AND EXISTS (
			SELECT 1` + visibleIssueNotesSource + ` AND note.id=selected.id
		)`

// ReadNoteEdit returns the current body and version only to an authorized editor.
func (r *IssueReader) ReadNoteEdit(ctx context.Context, actor, issueID, noteID string) (issues.NoteEditState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteEditState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteEditState{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	state, err := readEditableNote(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteEditState{}, err
	}
	return state, nil
}

// EditNote serializes changes through the owning issue lock and records only changed bodies.
func (r *IssueReader) EditNote(ctx context.Context, actor string, draft issues.NoteEditDraft) (issues.NoteEditState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.NoteID) {
		return issues.NoteEditState{}, issues.ErrIssueUnavailable
	}
	draft, err := draft.Normalize()
	if err != nil {
		return issues.NoteEditState{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteEditState{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	state, err := readEditableNote(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	if state.Version != draft.ExpectedVersion {
		return issues.NoteEditState{}, issues.ErrNoteStale
	}
	if state.Body != draft.Body {
		if err := writeNoteRevision(ctx, tx, actor, draft.Body, &state); err != nil {
			return issues.NoteEditState{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteEditState{}, err
	}
	return state, nil
}

func readEditableNote(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteEditState, error) {
	var state issues.NoteEditState
	var author, status string
	var role *projects.Role
	var ownerThreshold, otherThreshold, readonlyOverride projects.Role
	err := tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, selected.id::text, selected.note, selected.note_version,
			selected.author_id, i.status, i.read_role, COALESCE(policy.owner_edit_threshold, 55),
			COALESCE(policy.other_edit_threshold, 55), COALESCE(policy.readonly_override, 70)`+visibleNoteActionSource, args...).Scan(&state.IssueID, &state.ProjectID, &state.NoteID, &state.Body, &state.Version,
		&author, &status, &role, &ownerThreshold, &otherThreshold, &readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteEditState{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteEditState{}, err
	}
	threshold := otherThreshold
	if author == actor {
		threshold = ownerThreshold
	}
	if role == nil || !role.Valid() || !threshold.Valid() || !readonlyOverride.Valid() || *role < threshold {
		return issues.NoteEditState{}, issues.ErrNoteForbidden
	}
	if noteStatusReadOnly(status, *role, readonlyOverride) {
		return issues.NoteEditState{}, issues.ErrNoteReadOnly
	}
	return state, nil
}

func writeNoteRevision(ctx context.Context, tx pgx.Tx, actor, body string, state *issues.NoteEditState) error {
	var version int64
	var updated time.Time
	err := tx.QueryRow(ctx, `UPDATE issue_notes SET note=$3, note_version=note_version+1,
		updated_at=GREATEST(updated_at, statement_timestamp())
		WHERE issue_id=$1::uuid AND id=$2::uuid AND note_version=$4
		RETURNING note_version, updated_at`, state.IssueID, state.NoteID, body, state.Version).Scan(&version, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.ErrNoteStale
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_note_revisions
		(note_id, issue_id, version, actor_id, previous_body, body, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7)`,
		state.NoteID, state.IssueID, version, actor, state.Body, body, updated); err != nil {
		return err
	}
	if err := touchNoteIssue(ctx, tx, state.IssueID, updated); err != nil {
		return err
	}
	state.Body, state.Version, state.Changed = body, version, true
	return nil
}
