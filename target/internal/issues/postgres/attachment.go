package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// SR-337: listing and downloading attachments use the same issue and note policy.
// The caller supplies authorized_issues and the owning issue ID in $4.
const visibleIssueAttachments = `
	FROM authorized_issues i
	JOIN issue_attachments file ON file.issue_id=i.id
	LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
	LEFT JOIN LATERAL (` + VisibleIssueNotes + `) visible_note ON visible_note.id=file.note_id
	WHERE i.id=$4::uuid AND (file.note_id IS NULL OR visible_note.id IS NOT NULL)`

// ReadAttachment reads authorization, metadata and bytes in one read-only snapshot.
func (r *IssueReader) ReadAttachment(ctx context.Context, actor, issueID, attachmentID string) (issues.AttachmentContent, error) {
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
	var attachment issues.AttachmentContent
	err = tx.QueryRow(ctx, cte+`SELECT file.filename, file.media_type, file.bytes`+visibleIssueAttachments+`
		AND file.id=$5::uuid`, append(args, issueID, attachmentID)...).Scan(&attachment.Filename, &attachment.MediaType, &attachment.Bytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.AttachmentContent{}, issues.ErrAttachmentUnavailable
	}
	if err != nil {
		return issues.AttachmentContent{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.AttachmentContent{}, err
	}
	return attachment, nil
}
