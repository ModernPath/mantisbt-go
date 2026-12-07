package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// ReadNoteVisibility returns the current visibility and version to an authorized actor.
func (r *IssueReader) ReadNoteVisibility(ctx context.Context, actor, issueID, noteID string) (issues.NoteVisibilityState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	state, err := readNoteVisibility(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteVisibilityState{}, err
	}
	return state, nil
}

// ChangeNoteVisibility shares the parent issue lock and version with note body edits.
func (r *IssueReader) ChangeNoteVisibility(ctx context.Context, actor string, draft issues.NoteVisibilityDraft) (issues.NoteVisibilityState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.NoteID) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	if err := draft.Validate(); err != nil {
		return issues.NoteVisibilityState{}, err
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	state, err := readNoteVisibility(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	if state.Version != draft.ExpectedVersion {
		return issues.NoteVisibilityState{}, issues.ErrNoteStale
	}
	if state.Visibility != draft.Visibility {
		if err := writeNoteVisibility(ctx, tx, actor, draft.Visibility, &state); err != nil {
			return issues.NoteVisibilityState{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.NoteVisibilityState{}, err
	}
	return state, nil
}

func readNoteVisibility(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteVisibilityState, error) {
	var state issues.NoteVisibilityState
	var author, status string
	var role *projects.Role
	var ownerThreshold, otherEditThreshold, visibilityThreshold, readonlyOverride projects.Role
	err := tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, selected.id::text, selected.visibility, selected.note_version,
			selected.author_id, i.status, i.read_role, COALESCE(policy.owner_visibility_threshold, 40),
			COALESCE(policy.other_edit_threshold, 55), COALESCE(policy.visibility_threshold, 40),
			COALESCE(policy.readonly_override, 70)`+visibleNoteActionSource, args...).Scan(
		&state.IssueID, &state.ProjectID, &state.NoteID, &state.Visibility, &state.Version, &author, &status, &role,
		&ownerThreshold, &otherEditThreshold, &visibilityThreshold, &readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	if role == nil || !role.Valid() || !readonlyOverride.Valid() {
		return issues.NoteVisibilityState{}, issues.ErrNoteForbidden
	}
	if author == actor {
		if !ownerThreshold.Valid() || *role < ownerThreshold {
			return issues.NoteVisibilityState{}, issues.ErrNoteForbidden
		}
	} else if !otherEditThreshold.Valid() || !visibilityThreshold.Valid() || *role < otherEditThreshold || *role < visibilityThreshold {
		return issues.NoteVisibilityState{}, issues.ErrNoteForbidden
	}
	if noteStatusReadOnly(status, *role, readonlyOverride) {
		return issues.NoteVisibilityState{}, issues.ErrNoteReadOnly
	}
	return state, nil
}

func writeNoteVisibility(ctx context.Context, tx pgx.Tx, actor, visibility string, state *issues.NoteVisibilityState) error {
	var version int64
	err := tx.QueryRow(ctx, `UPDATE issue_notes SET visibility=$3, note_version=note_version+1
		WHERE issue_id=$1::uuid AND id=$2::uuid AND note_version=$4
		RETURNING note_version`, state.IssueID, state.NoteID, visibility, state.Version).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.ErrNoteStale
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_rehearsal_note_visibility
		(note_id, issue_id, version, actor_id, previous_visibility, visibility, created_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, statement_timestamp())`,
		state.NoteID, state.IssueID, version, actor, state.Visibility, visibility); err != nil {
		return err
	}
	state.Visibility, state.Version, state.Changed = visibility, version, true
	return nil
}
