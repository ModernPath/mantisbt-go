package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// ReadAttachmentRemoval supplies the scoped confirmation metadata without selecting bytes.
func (r *IssueReader) ReadAttachmentRemoval(ctx context.Context, actor, issueID, attachmentID string) (issues.AttachmentRemovalState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(attachmentID) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	state, err := readAttachmentRemoval(ctx, tx, cte, append(args, issueID, attachmentID), actor)
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	return state, nil
}

// RemoveAttachment rechecks the selected file under the owning issue lock before removal.
func (r *IssueReader) RemoveAttachment(ctx context.Context, actor string, draft issues.AttachmentRemovalDraft) (issues.AttachmentRemovalState, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) || !issues.ValidID(draft.AttachmentID) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	defer rollbackNoteWrite(tx)
	cte, args, err := r.lockAuthorizedNoteIssue(ctx, tx, actor, draft.IssueID)
	if errors.Is(err, issues.ErrIssueUnavailable) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	state, err := readAttachmentRemoval(ctx, tx, cte, append(args, draft.AttachmentID), actor)
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if err := draft.CheckVersion(state); err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if err := writeAttachmentRemoval(ctx, tx, actor, state); err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	return state, nil
}

func readAttachmentRemoval(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.AttachmentRemovalState, error) {
	var state issues.AttachmentRemovalState
	var uploader, status string
	var role *projects.Role
	var threshold, readonlyOverride projects.Role
	var allowOwner bool
	err := tx.QueryRow(ctx, cte+`, visible_file AS (
		SELECT i.id AS issue_id, i.project_id, i.status, i.read_role, file.id, file.note_id, file.filename, file.author_id`+
		visibleIssueAttachments+` AND file.id=$5::uuid
	)
	SELECT file.issue_id::text, file.project_id::text, file.id::text, COALESCE(file.note_id::text,''), file.filename,
		COALESCE(note.note_version,0), file.author_id, file.status, file.read_role,
		COALESCE(policy.delete_threshold,55), COALESCE(policy.allow_owner_delete,false), COALESCE(note_action.readonly_override,70)
	FROM visible_file file
	LEFT JOIN issue_notes note ON note.issue_id=file.issue_id AND note.id=file.note_id
	LEFT JOIN issue_rehearsal_attachment_policy policy ON policy.project_id=file.project_id
	LEFT JOIN issue_rehearsal_note_policy note_action ON note_action.project_id=file.project_id`, args...).Scan(
		&state.IssueID, &state.ProjectID, &state.AttachmentID, &state.NoteID, &state.Filename, &state.NoteVersion,
		&uploader, &status, &role, &threshold, &allowOwner, &readonlyOverride)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if role == nil || !role.Valid() || !threshold.Valid() || !readonlyOverride.Valid() ||
		(*role < threshold && !(allowOwner && uploader == actor)) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentRemovalForbidden
	}
	if noteStatusReadOnly(status, *role, readonlyOverride) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentRemovalReadOnly
	}
	return state, nil
}

func writeAttachmentRemoval(ctx context.Context, tx pgx.Tx, actor string, state issues.AttachmentRemovalState) error {
	// Imported files have one source alias. Native fixture files have none.
	var sourceInstance, sourceEntity *string
	var sourceFileID *int32
	err := tx.QueryRow(ctx, `DELETE FROM issue_rehearsal_source_attachments WHERE attachment_id=$1::uuid
		RETURNING source_instance, source_entity, source_file_id`, state.AttachmentID).
		Scan(&sourceInstance, &sourceEntity, &sourceFileID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	removed, err := tx.Exec(ctx, `DELETE FROM issue_rehearsal_attachments
		WHERE issue_id=$1::uuid AND id=$2::uuid AND note_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid`,
		state.IssueID, state.AttachmentID, state.NoteID)
	if err != nil {
		return err
	}
	if removed.RowsAffected() == 0 {
		return issues.ErrAttachmentUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO issue_rehearsal_attachment_removals
		(attachment_id, issue_id, note_id, actor_id, source_instance, source_entity, source_file_id, created_at)
		VALUES ($1::uuid, $2::uuid, NULLIF($3,'')::uuid, $4, $5, $6, $7, statement_timestamp())`,
		state.AttachmentID, state.IssueID, state.NoteID, actor, sourceInstance, sourceEntity, sourceFileID)
	return err
}
