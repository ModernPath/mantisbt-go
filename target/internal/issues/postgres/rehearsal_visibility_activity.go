package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// ReadImportedConversationWithVisibility adds note-scoped activity to the Inspector rehearsal.
func (r *IssueReader) ReadImportedConversationWithVisibility(ctx context.Context, tx pgx.Tx, actor, issueID string) (issues.ImportedConversation, error) {
	return r.readImportedConversation(ctx, tx, actor, issueID, true, false, false)
}

func (r *IssueReader) readImportedVisibilityChanges(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.ImportedVisibilityChange, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT event.note_id::text, event.actor_id, event.previous_visibility, event.visibility, event.version
		FROM authorized_issues i
		JOIN issue_rehearsal_note_visibility event ON event.issue_id=i.id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		WHERE i.id=$4::uuid AND EXISTS (
			SELECT 1`+visibleIssueNotesSource+` AND note.id=event.note_id
		)
		ORDER BY event.created_at, event.note_id, event.version`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := make([]issues.ImportedVisibilityChange, 0)
	var actorIDs []string
	seen := make(map[string]bool)
	for rows.Next() {
		var change issues.ImportedVisibilityChange
		if err := rows.Scan(&change.NoteID, &change.Actor, &change.Previous, &change.Visibility, &change.Version); err != nil {
			return nil, err
		}
		changes = append(changes, change)
		if !seen[change.Actor] {
			actorIDs = append(actorIDs, change.Actor)
			seen[change.Actor] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	labels, err := r.importedActorLabels(ctx, tx, actorIDs)
	if err != nil {
		return nil, err
	}
	for index := range changes {
		label, ok := r.displayName(labels, changes[index].Actor)
		if !ok || label == "" {
			return nil, issues.ErrIssueProjection
		}
		changes[index].Actor = label
	}
	return changes, nil
}
