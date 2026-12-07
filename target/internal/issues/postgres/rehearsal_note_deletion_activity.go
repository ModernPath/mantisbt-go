package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// ReadImportedConversationWithDeletion adds sanitized note removal activity to the Inspector.
func (r *IssueReader) ReadImportedConversationWithDeletion(ctx context.Context, tx pgx.Tx, actor, issueID string, includeVisibility bool) (issues.ImportedConversation, error) {
	return r.readImportedConversation(ctx, tx, actor, issueID, includeVisibility, true, false)
}

func (r *IssueReader) readImportedNoteDeletions(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.ImportedNoteDeletion, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT event.actor_id, event.version
		FROM authorized_issues i
		JOIN issue_rehearsal_note_deletions event ON event.issue_id=i.id
		JOIN issue_notes tombstone ON tombstone.id=event.note_id AND tombstone.issue_id=i.id AND tombstone.visibility='deleted'
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		WHERE i.id=$4::uuid AND (
			tombstone.author_id=$1 OR event.actor_id=$1 OR i.read_role >= `+privateNoteReadThreshold+`
		)
		ORDER BY event.created_at, event.note_id, event.version`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deletions := make([]issues.ImportedNoteDeletion, 0)
	var actorIDs []string
	seen := make(map[string]bool)
	for rows.Next() {
		var item issues.ImportedNoteDeletion
		if err := rows.Scan(&item.Actor, &item.Version); err != nil {
			return nil, err
		}
		deletions = append(deletions, item)
		if !seen[item.Actor] {
			actorIDs = append(actorIDs, item.Actor)
			seen[item.Actor] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	labels, err := r.importedActorLabels(ctx, tx, actorIDs)
	if err != nil {
		return nil, err
	}
	for index := range deletions {
		label, ok := r.displayName(labels, deletions[index].Actor)
		if !ok || label == "" {
			return nil, issues.ErrIssueProjection
		}
		deletions[index].Actor = label
	}
	return deletions, nil
}
