package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

func (r *IssueReader) ReadAttachmentRemoval(ctx context.Context, actor, issueID, fileID string) (issues.AttachmentRemovalState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(fileID) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	state, err := readRemovableAttachment(ctx, tx, cte, append(args, issueID, fileID), actor)
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	return state, tx.Commit(ctx)
}

const selectAttachmentRemovalPolicy = `file.uploader_id, i.status, i.read_role,
	COALESCE((SELECT p.remove_threshold FROM issue_attachment_upload_policies p WHERE p.project_id=i.project_id),55),
	COALESCE((SELECT p.allow_owner_remove FROM issue_attachment_upload_policies p WHERE p.project_id=i.project_id),false),
	COALESCE((SELECT p.readonly_override FROM issue_note_policies p WHERE p.project_id=i.project_id),70)`

type attachmentRemovalPolicy struct {
	uploader, status    string
	role                *projects.Role
	threshold, override projects.Role
	allowOwner          bool
}

func (p attachmentRemovalPolicy) canRemove(actor string) bool {
	return p.threshold.Valid() && p.override.Valid() &&
		((p.allowOwner && p.uploader == actor) || (p.role != nil && p.role.Valid() && *p.role >= p.threshold)) &&
		((p.status != "resolved" && p.status != "closed") || (p.role != nil && p.role.Valid() && *p.role >= p.override))
}

func readRemovableAttachment(ctx context.Context, tx pgx.Tx, cte string, args []any, actor string) (issues.AttachmentRemovalState, error) {
	var state issues.AttachmentRemovalState
	var policy attachmentRemovalPolicy
	err := tx.QueryRow(ctx, cte+`SELECT i.project_id::text, COALESCE(file.note_id::text,''), file.removal_identity::text,
		i.attachment_status_generation, COALESCE((SELECT n.version FROM issue_notes n WHERE n.id=file.note_id),0),
		file.filename, `+selectAttachmentRemovalPolicy+
		visibleIssueAttachments+` AND file.id=$5::uuid`, args...).Scan(&state.Scope.ProjectID, &state.Scope.NoteID,
		&state.Scope.FileIdentity, &state.Scope.StatusGeneration, &state.Scope.NoteVersion, &state.Filename,
		&policy.uploader, &policy.status, &policy.role, &policy.threshold, &policy.allowOwner, &policy.override)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return state, err
	}
	if !policy.canRemove(actor) {
		return state, issues.ErrAttachmentRemovalForbidden
	}
	return state, nil
}

// SR-339 resolves eligibility before evaluating the proof and changes only the locked file.
func (r *IssueReader) RemoveAttachment(ctx context.Context, actor, issueID, fileID string, proof *issues.AttachmentRemovalProof) (issues.AttachmentRemovalState, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(fileID) {
		return issues.AttachmentRemovalState{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	defer rollbackNoteTransaction(tx)
	var projectID string
	err = tx.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id=$1::uuid`, issueID).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if err := LockAttachmentAuthorization(ctx, tx, actor, projectID); err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	scope, cte, args, err := r.lockNoteIssue(ctx, tx, actor, issueID)
	if errors.Is(err, issues.ErrIssueUnavailable) || (err == nil && scope.projectID != projectID) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	var noteID string
	err = tx.QueryRow(ctx, `SELECT COALESCE(note_id::text,'') FROM issue_attachments WHERE issue_id=$1::uuid AND id=$2::uuid`, issueID, fileID).Scan(&noteID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentRemovalState{}, err
	}
	if noteID != "" {
		var locked string
		err := tx.QueryRow(ctx, `SELECT id::text FROM issue_notes WHERE issue_id=$1::uuid AND id=$2::uuid FOR UPDATE`, issueID, noteID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			err = issues.ErrAttachmentUnavailable
		}
		if err != nil {
			return issues.AttachmentRemovalState{}, err
		}
	}
	state, err := readRemovableAttachment(ctx, tx, cte, append(args, fileID), actor)
	if err != nil {
		return state, err
	}
	if state.Scope.NoteID != noteID {
		return state, issues.ErrAttachmentUnavailable
	}
	if proof == nil || proof.Scope.ProjectID != projectID || proof.Scope.NoteID != noteID {
		return state, issues.ErrAttachmentRemovalForbidden
	}
	if proof.Scope != state.Scope || !time.Now().Before(proof.ExpiresAt) {
		return state, issues.ErrAttachmentRemovalStale
	}
	result, err := tx.Exec(ctx, `DELETE FROM issue_attachments WHERE issue_id=$1::uuid AND id=$2::uuid
		AND note_id IS NOT DISTINCT FROM NULLIF($3,'')::uuid AND removal_identity=$4::uuid`,
		issueID, fileID, noteID, state.Scope.FileIdentity)
	if err != nil {
		return state, err
	}
	if result.RowsAffected() == 0 {
		return state, issues.ErrAttachmentUnavailable
	}
	if _, err := tx.Exec(ctx, `INSERT INTO issue_attachment_activity (issue_id,note_id,actor_id,event_type)
		VALUES ($1::uuid,NULLIF($2,'')::uuid,$3,'attachment_removed')`, issueID, noteID, actor); err != nil {
		return state, err
	}
	if _, err := tx.Exec(ctx, `UPDATE issues SET updated_at=clock_timestamp() WHERE id=$1::uuid`, issueID); err != nil {
		return state, err
	}
	return state, tx.Commit(ctx)
}
