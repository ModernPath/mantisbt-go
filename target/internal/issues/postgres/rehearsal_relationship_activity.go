package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

func (r *IssueReader) readRelationshipActivity(ctx context.Context, tx pgx.Tx, cte string, args []any, issueID string) ([]issues.RelationshipActivity, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT event.relationship_id::text, peer.id::text, peer.project_id::text, peer.summary,
			event.actor_id, event.action, event.previous_kind, event.next_kind, event.created_at
		FROM issue_rehearsal_relationship_history event
		JOIN authorized_issues source ON source.id=event.issue_id
		JOIN authorized_issues peer ON peer.id=event.peer_issue_id
		WHERE source.id=$4::uuid
		ORDER BY event.created_at DESC,event.id DESC LIMIT 20`, append(args, issueID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activity := make([]issues.RelationshipActivity, 0)
	var actors []string
	seen := make(map[string]bool)
	for rows.Next() {
		var entry issues.RelationshipActivity
		if err := rows.Scan(&entry.RelationshipID, &entry.PeerIssueID, &entry.PeerProjectID, &entry.PeerSummary,
			&entry.Actor, &entry.Action, &entry.PreviousKind, &entry.NextKind, &entry.CreatedAt); err != nil {
			return nil, err
		}
		entry.CreatedAt = entry.CreatedAt.UTC()
		activity = append(activity, entry)
		if !seen[entry.Actor] {
			actors = append(actors, entry.Actor)
			seen[entry.Actor] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	labels, err := r.importedActorLabels(ctx, tx, actors)
	if err != nil {
		return nil, err
	}
	for index := range activity {
		label, ok := r.displayName(labels, activity[index].Actor)
		if !ok || label == "" {
			return nil, issues.ErrIssueProjection
		}
		activity[index].Actor = label
	}
	return activity, nil
}
