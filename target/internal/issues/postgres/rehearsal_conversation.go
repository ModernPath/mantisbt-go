package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// ReadImportedConversation keeps authorization and the Inspector projection in the caller's snapshot.
func (r *IssueReader) ReadImportedConversation(ctx context.Context, tx pgx.Tx, actor, issueID string) (issues.ImportedConversation, error) {
	return r.readImportedConversation(ctx, tx, actor, issueID, false, false, false)
}

func (r *IssueReader) readImportedConversation(ctx context.Context, tx pgx.Tx, actor, issueID string, includeVisibility, includeDeletion, includeRevisionLinks bool) (issues.ImportedConversation, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return issues.ImportedConversation{}, issues.ErrIssueUnavailable
	}
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.ImportedConversation{}, err
	}
	args = append(args, issueID)
	notes, err := r.readIssueNotes(ctx, tx, cte, args)
	if err != nil {
		return issues.ImportedConversation{}, err
	}
	attachments, err := readImportedAttachments(ctx, tx, cte, args)
	if err != nil {
		return issues.ImportedConversation{}, err
	}
	conversation := issues.ImportedConversation{Notes: notes, Attachments: attachments}
	if includeVisibility {
		conversation.VisibilityChanges, err = r.readImportedVisibilityChanges(ctx, tx, cte, args)
		if err != nil {
			return issues.ImportedConversation{}, err
		}
	}
	if includeDeletion {
		conversation.Deletions, err = r.readImportedNoteDeletions(ctx, tx, cte, args)
		if err != nil {
			return issues.ImportedConversation{}, err
		}
	}
	if includeRevisionLinks {
		conversation.RevisionNoteIDs, err = readRevisionNoteIDs(ctx, tx, cte, args)
		if err != nil {
			return issues.ImportedConversation{}, err
		}
	}
	return conversation, nil
}

func readImportedAttachments(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.ImportedAttachment, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT file.id::text, file.filename, COALESCE(file.note_id::text, ''), file.byte_count`+
		visibleIssueAttachments+`
		ORDER BY file.created_at, file.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	attachments := make([]issues.ImportedAttachment, 0)
	for rows.Next() {
		var file issues.ImportedAttachment
		if err := rows.Scan(&file.ID, &file.Name, &file.NoteID, &file.ByteCount); err != nil {
			return nil, err
		}
		attachments = append(attachments, file)
	}
	return attachments, rows.Err()
}
