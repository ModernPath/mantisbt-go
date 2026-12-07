package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const selectNoteEditPolicy = `
	COALESCE(policy.owner_edit_threshold, 55), COALESCE(policy.other_edit_threshold, 55),
	COALESCE(policy.readonly_override, 70)`

type noteEditPolicy struct {
	status                 string
	role                   *projects.Role
	owner, other, override projects.Role
}

func (p noteEditPolicy) authorize(owner bool) error {
	threshold := p.other
	if owner {
		threshold = p.owner
	}
	if p.role == nil || !p.role.Valid() || !threshold.Valid() || !p.override.Valid() || *p.role < threshold {
		return issues.ErrNoteForbidden
	}
	if (p.status == "resolved" || p.status == "closed") && *p.role < p.override {
		return issues.ErrNoteReadOnly
	}
	return nil
}

func (r *IssueReader) ReadNoteEdit(ctx context.Context, actor, issueID, noteID string) (issues.NoteEditState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(noteID) {
		return issues.NoteEditState{}, issues.ErrIssueUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.NoteEditState{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	state, err := readEditableNote(ctx, tx, cte, append(args, issueID, noteID), actor)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	return state, tx.Commit(ctx)
}

func rollbackNoteTransaction(tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

func readEditableNote(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.NoteEditState, error) {
	var state issues.NoteEditState
	var policy noteEditPolicy
	var author string
	err := tx.QueryRow(ctx, cte+`SELECT i.project_id::text, visible.note, current_note.version,
		visible.author_id, i.status, i.read_role, `+selectNoteEditPolicy+`
		FROM authorized_issues i
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		CROSS JOIN LATERAL (`+VisibleIssueNotes+`) visible
		JOIN issue_notes current_note ON current_note.id=visible.id
		WHERE i.id=$4::uuid AND visible.id=$5::uuid`, args...).Scan(
		&state.ProjectID, &state.Body, &state.Version, &author, &policy.status, &policy.role,
		&policy.owner, &policy.other, &policy.override)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteEditState{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.NoteEditState{}, err
	}
	return state, policy.authorize(author == actor)
}

// Epic 945 S3: one issue lock guards the permission read, version check, new text,
// protected revision, scoped activity, and issue update in the same transaction.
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
	defer rollbackNoteTransaction(tx)
	_, cte, args, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	state, err := readEditableNote(ctx, tx, cte, append(args, draft.NoteID), actor)
	if err != nil {
		return issues.NoteEditState{}, err
	}
	if draft.Version != state.Version {
		return issues.NoteEditState{}, issues.ErrNoteStale
	}
	if draft.Body == state.Body {
		return state, tx.Commit(ctx)
	}
	var editedAt time.Time
	var version int64
	err = tx.QueryRow(ctx, `UPDATE issue_notes SET note=$3, version=version+1,
		edited_at=GREATEST(edited_at, clock_timestamp())
		WHERE issue_id=$1::uuid AND id=$2::uuid AND version=$4 RETURNING version, edited_at`,
		draft.IssueID, draft.NoteID, draft.Body, draft.Version).Scan(&version, &editedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.NoteEditState{}, issues.ErrNoteStale
	}
	if err != nil {
		return issues.NoteEditState{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_revisions (issue_id,note_id,version,actor_id,previous_body,body,created_at)
		VALUES ($1::uuid,$2::uuid,$3,$4,$5,$6,$7)`,
		draft.IssueID, draft.NoteID, version, actor, state.Body, draft.Body, editedAt); err != nil {
		return issues.NoteEditState{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_note_activity (issue_id,note_id,actor_id,event_type,created_at)
		VALUES ($1::uuid,$2::uuid,$3,'note_edited',$4)`, draft.IssueID, draft.NoteID, actor, editedAt); err != nil {
		return issues.NoteEditState{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=GREATEST(updated_at, $2::timestamptz) WHERE id=$1::uuid`,
		draft.IssueID, editedAt); err != nil {
		return issues.NoteEditState{}, err
	}
	state.Body, state.Version = draft.Body, version
	return state, tx.Commit(ctx)
}
