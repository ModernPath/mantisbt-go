package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

func (r *IssueReader) AttachmentUploadLimits(ctx context.Context, actor, issueID, noteID string) (issues.AttachmentUploadLimits, error) {
	if !validUploadParent(actor, issueID, noteID) {
		return issues.AttachmentUploadLimits{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentUploadLimits{}, err
	}
	defer rollbackNoteTransaction(tx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentUploadLimits{}, err
	}
	policy, err := readAttachmentUploadPolicy(ctx, tx, cte, append(args, issueID), actor, noteID)
	if err != nil {
		return issues.AttachmentUploadLimits{}, err
	}
	return policy.Limits, tx.Commit(ctx)
}

// SR-338: resolve current access under shared authorization guards, then commit the ordered batch and receipt together.
func (r *IssueReader) UploadAttachments(ctx context.Context, actor string, draft issues.AttachmentUploadDraft) (issues.AttachmentUploadResult, error) {
	if !validUploadParent(actor, draft.IssueID, draft.NoteID) {
		return issues.AttachmentUploadResult{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	defer rollbackNoteTransaction(tx)
	var projectID string
	err = tx.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id=$1::uuid`, draft.IssueID).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	if err := LockAttachmentAuthorization(ctx, tx, actor, projectID); err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	scope, cte, args, err := r.lockNoteIssue(ctx, tx, actor, draft.IssueID)
	if errors.Is(err, issues.ErrIssueUnavailable) || (err == nil && scope.projectID != projectID) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	if draft.NoteID != "" {
		var locked string
		err := tx.QueryRow(ctx, `SELECT id::text FROM issue_notes WHERE issue_id=$1::uuid AND id=$2::uuid FOR UPDATE`, draft.IssueID, draft.NoteID).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			err = issues.ErrAttachmentUnavailable
		}
		if err != nil {
			return issues.AttachmentUploadResult{}, err
		}
	}
	policy, err := readAttachmentUploadPolicy(ctx, tx, cte, args, actor, draft.NoteID)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	files, fingerprint, err := policy.Process(draft)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	// Use one operation-scoped key across all authorized parents. Actor and key are encoded separately.
	key, err := json.Marshal([2]string{actor, draft.SubmissionKey})
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('workspace.attachment-upload:' || current_database() || ':' || current_schema() || ':' || $1, 0))`, string(key)); err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	previous, found, err := existingAttachmentUpload(ctx, tx, actor, draft, fingerprint)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	if found {
		return previous, tx.Commit(ctx)
	}
	result, err := saveAttachmentUpload(ctx, tx, actor, draft, files, fingerprint)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	return result, tx.Commit(ctx)
}

// LockAttachmentAuthorization takes actor then project for all attachment commands.
// Direct operator row writes participate through the matching policy triggers.
func LockAttachmentAuthorization(ctx context.Context, tx pgx.Tx, actor, projectID string) error {
	const lock = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	if _, err := tx.Exec(ctx, lock, "actor", actor); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, lock, "project", projectID)
	return err
}

func validUploadParent(actor, issueID, noteID string) bool {
	return actor != "" && issues.ValidID(issueID) && (noteID == "" || issues.ValidID(noteID))
}

func readAttachmentUploadPolicy(ctx context.Context, tx pgx.Tx, cte string, args []any, actor, noteID string) (issues.AttachmentUploadPolicy, error) {
	var policy issues.AttachmentUploadPolicy
	var allowed, reporterOverride bool
	var role *projects.Role
	var threshold, readOnlyOverride projects.Role
	var fileBytes int64
	var fileCount int
	var reporter, status string
	if noteID != "" {
		_, err := readEditableNote(ctx, tx, cte, append(args, noteID), actor)
		switch {
		case errors.Is(err, issues.ErrIssueUnavailable):
			return policy, issues.ErrAttachmentUnavailable
		case errors.Is(err, issues.ErrNoteForbidden), errors.Is(err, issues.ErrNoteReadOnly):
			return policy, issues.ErrAttachmentUploadForbidden
		case err != nil:
			return policy, err
		}
	}
	err := tx.QueryRow(ctx, cte+`SELECT i.reporter_id, i.status, i.read_role, COALESCE(note_policy.readonly_override,70),
		COALESCE(policy.enabled,true), COALESCE(policy.upload_threshold,25), COALESCE(policy.allow_reporter,true),
		COALESCE(policy.max_file_bytes,5242880), COALESCE(policy.max_files,10),
		COALESCE(policy.allowed_extensions,ARRAY[]::text[]), COALESCE(policy.denied_extensions,ARRAY['svg']::text[]),
		COALESCE(policy.media_types,'{}'::jsonb) FROM authorized_issues i
		LEFT JOIN issue_attachment_upload_policies policy ON policy.project_id=i.project_id
		LEFT JOIN issue_note_policies note_policy ON note_policy.project_id=i.project_id WHERE i.id=$4::uuid`, args...).Scan(
		&reporter, &status, &role, &readOnlyOverride, &allowed, &threshold, &reporterOverride,
		&fileBytes, &fileCount, &policy.Allow, &policy.Deny, &policy.MediaTypes)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return policy, err
	}
	if !allowed || (!(reporterOverride && reporter == actor) && (role == nil || !role.Valid() || *role < threshold)) ||
		((status == "resolved" || status == "closed") && (role == nil || !role.Valid() || *role < readOnlyOverride)) {
		return policy, issues.ErrAttachmentUploadForbidden
	}
	policy.Limits, err = issues.NewAttachmentUploadLimits(fileBytes, fileCount)
	if err != nil {
		return policy, err
	}
	return policy, policy.Validate()
}

func existingAttachmentUpload(ctx context.Context, tx pgx.Tx, actor string, draft issues.AttachmentUploadDraft, fingerprint [32]byte) (issues.AttachmentUploadResult, bool, error) {
	var previous issues.AttachmentUploadResult
	var issue, note string
	var digest []byte
	err := tx.QueryRow(ctx, `SELECT issue_id::text, COALESCE(note_id::text,''), fingerprint, result
		FROM issue_attachment_upload_receipts WHERE actor_id=$1 AND submission_key=$2`, actor, draft.SubmissionKey).Scan(&issue, &note, &digest, &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return previous, false, nil
	}
	if err != nil {
		return previous, false, err
	}
	if issue != draft.IssueID || note != draft.NoteID || !bytes.Equal(digest, fingerprint[:]) {
		return issues.AttachmentUploadResult{}, false, issues.ErrAttachmentUploadConflict
	}
	return previous, true, nil
}

func saveAttachmentUpload(ctx context.Context, tx pgx.Tx, actor string, draft issues.AttachmentUploadDraft, files []issues.AttachmentContent, fingerprint [32]byte) (issues.AttachmentUploadResult, error) {
	receipts, err := saveAttachmentFiles(ctx, tx, actor, draft.IssueID, draft.NoteID, files)
	if err != nil {
		return issues.AttachmentUploadResult{}, err
	}
	result := issues.AttachmentUploadResult{Files: receipts}
	_, err = tx.Exec(ctx, `INSERT INTO issue_attachment_upload_receipts (actor_id,submission_key,issue_id,note_id,fingerprint,result)
		VALUES ($1,$2,$3::uuid,NULLIF($4,'')::uuid,$5,$6::jsonb)`, actor, draft.SubmissionKey, draft.IssueID, draft.NoteID, fingerprint[:], result)
	return result, err
}

func saveAttachmentFiles(ctx context.Context, tx pgx.Tx, actor, issueID, noteID string, files []issues.AttachmentContent) ([]issues.AttachmentReceipt, error) {
	receipts := make([]issues.AttachmentReceipt, 0, len(files))
	for _, file := range files {
		receipt := issues.AttachmentReceipt{Filename: file.Filename, MediaType: file.MediaType, ByteCount: len(file.Bytes)}
		err := tx.QueryRow(ctx, `INSERT INTO issue_attachments (issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
			VALUES ($1::uuid,NULLIF($2,'')::uuid,$3,$4,$5,$6,$7) RETURNING id::text`,
			issueID, noteID, actor, file.Filename, file.MediaType, len(file.Bytes), file.Bytes).Scan(&receipt.ID)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO issue_attachment_activity (issue_id,note_id,actor_id,event_type)
			VALUES ($1::uuid,NULLIF($2,'')::uuid,$3,'attachment_uploaded')`, issueID, noteID, actor); err != nil {
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	return receipts, nil
}
