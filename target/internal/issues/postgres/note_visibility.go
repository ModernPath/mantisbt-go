package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const selectNoteVisibilityThresholds = `
	COALESCE(policy.owner_visibility_threshold,40), COALESCE(policy.visibility_threshold,40)`

type noteVisibilityPolicy struct {
	noteEditPolicy
	ownerVisibility, otherVisibility projects.Role
}

func (p noteVisibilityPolicy) authorize(owner bool) error {
	editPolicy := p.noteEditPolicy
	if owner {
		editPolicy.owner = p.ownerVisibility
	} else if !p.otherVisibility.Valid() || editPolicy.role == nil || *editPolicy.role < p.otherVisibility {
		return issues.ErrNoteForbidden
	}
	return editPolicy.authorize(owner)
}

func (r *IssueReader) ReadNoteVisibility(ctx context.Context, actor, issueID, noteID string) (issues.NoteVisibilityState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	state, err := readChangeableNoteVisibility(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	return state, tx.Commit(ctx)
}

func readChangeableNoteVisibility(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteVisibilityState, error) {
	var state issues.NoteVisibilityState
	var policy noteVisibilityPolicy
	var author string
	err := tx.QueryRow(ctx, cte+`SELECT i.project_id::text, visible.visibility, current_note.version,
		visible.author_id, i.status, i.read_role, `+selectNoteEditPolicy+`, `+selectNoteVisibilityThresholds+`
		FROM authorized_issues i
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		CROSS JOIN LATERAL (`+VisibleIssueNotes+`) visible
		JOIN issue_notes current_note ON current_note.id=visible.id
		WHERE i.id=$4::uuid AND visible.id=$5::uuid`, args...).Scan(
		&state.ProjectID, &state.Visibility, &state.Version, &author, &policy.status, &policy.role,
		&policy.owner, &policy.other, &policy.override, &policy.ownerVisibility, &policy.otherVisibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	return state, policy.authorize(author == actor)
}

// Epic 945 S4: serialize permission, note version and attributed activity while
// leaving note-edit and issue timestamps alone.
func (r *IssueReader) ChangeNoteVisibility(ctx context.Context, actor string, draft issues.NoteVisibilityDraft) (issues.NoteVisibilityState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.NoteID) {
		return issues.NoteVisibilityState{}, issues.ErrIssueUnavailable
	}
	if !draft.Valid() {
		return issues.NoteVisibilityState{}, issues.ErrInvalidNote
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	defer rollbackNoteTransaction(tx)
	_, cte, args, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	state, err := readChangeableNoteVisibility(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	if draft.Version != state.Version {
		return issues.NoteVisibilityState{}, issues.ErrNoteStale
	}
	if draft.Visibility == state.Visibility {
		return state, tx.Commit(ctx)
	}
	err = tx.QueryRow(ctx, `UPDATE issue_notes SET visibility=$3,version=version+1
		WHERE issue_id=$1::uuid AND id=$2::uuid AND version=$4 RETURNING version`,
		draft.IssueID, draft.NoteID, draft.Visibility, draft.Version).Scan(&state.Version)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteVisibilityState{}, issues.ErrNoteStale
	}
	if err != nil {
		return issues.NoteVisibilityState{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_activity (issue_id,note_id,actor_id,event_type,created_at)
		VALUES ($1::uuid,$2::uuid,$3,'note_visibility_changed',clock_timestamp())`,
		draft.IssueID, draft.NoteID, actor); err != nil {
		return issues.NoteVisibilityState{}, err
	}
	state.Visibility = draft.Visibility
	return state, tx.Commit(ctx)
}
