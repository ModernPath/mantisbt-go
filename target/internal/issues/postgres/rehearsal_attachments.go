package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

const visibleIssueAttachments = `
		FROM authorized_issues i
		JOIN issue_rehearsal_attachments file ON file.issue_id=i.id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		WHERE i.id=$4::uuid AND (
			file.note_id IS NULL OR EXISTS (
				SELECT 1` + visibleIssueNotesSource + ` AND note.id=file.note_id
			)
		)`

// ReadAttachmentContent uses one snapshot for the parent issue, note visibility and bytes.
func (r *IssueReader) ReadAttachmentContent(ctx context.Context, actor, issueID, attachmentID string) (issues.AttachmentContent, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(attachmentID) {
		return issues.AttachmentContent{}, issues.ErrAttachmentUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.AttachmentContent{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.AttachmentContent{}, err
	}
	args = append(args, issueID, attachmentID)
	var file issues.AttachmentContent
	var byteCount int
	err = tx.QueryRow(ctx, cte+`
		SELECT file.filename, file.content_type, file.content, file.byte_count`+
		visibleIssueAttachments+` AND file.id=$5::uuid`, args...).Scan(&file.Name, &file.MediaType, &file.Bytes, &byteCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.AttachmentContent{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentContent{}, err
	}
	if byteCount != len(file.Bytes) {
		return issues.AttachmentContent{}, issues.ErrIssueProjection
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentContent{}, err
	}
	return file, nil
}
