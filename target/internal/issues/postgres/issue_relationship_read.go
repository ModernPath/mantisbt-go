package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
)

// Epic 944 L1/L3. Use current detail authorization for both endpoints and
// expose write identity only for active rows in the shared compatibility view.
func readIssueRelationships(ctx context.Context, tx pgx.Tx, cte string, args []any) ([]issues.Relationship, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT COALESCE(edge.id::text,''), COALESCE(edge.version,0),
			sibling.id::text, sibling.summary, edge.relationship_type,
			edge.source_issue_id=subject.id, edge.id IS NULL
		FROM issue_relationship_projection edge
		JOIN authorized_issues subject ON subject.id=$4::uuid
			AND (subject.id=edge.source_issue_id OR subject.id=edge.target_issue_id)
		JOIN authorized_issues sibling ON sibling.id=
			CASE WHEN edge.source_issue_id=subject.id THEN edge.target_issue_id ELSE edge.source_issue_id END
		ORDER BY sibling.id, edge.relationship_type`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var relations []issues.Relationship
	for rows.Next() {
		var relation issues.Relationship
		var outgoing bool
		if err := rows.Scan(&relation.ID, &relation.Version, &relation.SiblingID, &relation.SiblingSummary,
			&relation.Kind, &outgoing, &relation.ReadOnly); err != nil {
			return nil, err
		}
		if !outgoing {
			relation.Kind = issues.ComplementRelationship(relation.Kind)
		}
		relations = append(relations, relation)
	}
	return relations, rows.Err()
}
