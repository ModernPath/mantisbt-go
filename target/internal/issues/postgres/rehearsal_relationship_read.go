package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type relationshipEndpoint struct {
	id, project, summary, status string
	role                         *projects.Role
	threshold, override          projects.Role
}

func (endpoint relationshipEndpoint) mayWrite() bool {
	return endpoint.role != nil && endpoint.role.Valid() && endpoint.threshold.Valid() && endpoint.override.Valid() &&
		*endpoint.role >= endpoint.threshold && !noteStatusReadOnly(endpoint.status, *endpoint.role, endpoint.override)
}

type relationshipRecord struct {
	pair    issues.RelationshipPair
	id      string
	version int64
}

// ReadRelationships gives the Inspector only links whose opposite endpoint is currently visible.
func (r *IssueReader) ReadRelationships(ctx context.Context, tx pgx.Tx, actor, issueID string) (issues.RelationshipPanel, error) {
	if actor == "" || !issues.ValidID(issueID) {
		return issues.RelationshipPanel{}, issues.ErrRelationshipUnavailable
	}
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.RelationshipPanel{}, err
	}
	source, err := readRelationshipEndpoint(ctx, tx, cte, args, issueID)
	if err != nil {
		return issues.RelationshipPanel{}, err
	}
	links, err := readRelationshipViews(ctx, tx, cte, args, source, "")
	if err != nil {
		return issues.RelationshipPanel{}, err
	}
	history, err := r.readRelationshipActivity(ctx, tx, cte, args, source.id)
	if err != nil {
		return issues.RelationshipPanel{}, err
	}
	return issues.RelationshipPanel{MayWrite: source.mayWrite(), Links: links, History: history}, nil
}

// ReadRelationshipRemoval resolves the current visible counterpart and version for confirmation.
func (r *IssueReader) ReadRelationshipRemoval(ctx context.Context, actor, issueID, relationshipID string) (issues.RelationshipView, error) {
	if actor == "" || !issues.ValidID(issueID) || !issues.ValidID(relationshipID) {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.RelationshipView{}, err
	}
	defer tx.Rollback(ctx)
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	view, err := readRelationshipForRemoval(ctx, tx, cte, args, issueID, relationshipID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.RelationshipView{}, err
	}
	return view, nil
}

func readRelationshipEndpoint(ctx context.Context, tx pgx.Tx, cte string, args []any, issueID string) (relationshipEndpoint, error) {
	var endpoint relationshipEndpoint
	err := tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, i.summary, i.status, i.read_role,
			COALESCE(policy.write_threshold,40), COALESCE(policy.readonly_override,70)
		FROM authorized_issues i LEFT JOIN issue_rehearsal_relationship_policy policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid`, append(args, issueID)...).Scan(&endpoint.id, &endpoint.project, &endpoint.summary,
		&endpoint.status, &endpoint.role, &endpoint.threshold, &endpoint.override)
	if errors.Is(err, pgx.ErrNoRows) {
		return relationshipEndpoint{}, issues.ErrRelationshipUnavailable
	}
	return endpoint, err
}

func readRelationshipViews(ctx context.Context, tx pgx.Tx, cte string, args []any, source relationshipEndpoint, relationshipID string) ([]issues.RelationshipView, error) {
	rows, err := tx.Query(ctx, cte+`
		SELECT edge.relationship_id::text, edge.source_issue_id::text, edge.target_issue_id::text,
			edge.relationship_type, edge.relationship_version, peer.id::text, peer.project_id::text, peer.summary
		FROM issue_relationships edge
		JOIN authorized_issues peer ON peer.id=CASE WHEN edge.source_issue_id=$4::uuid
			THEN edge.target_issue_id ELSE edge.source_issue_id END
		WHERE (edge.source_issue_id=$4::uuid OR edge.target_issue_id=$4::uuid)
			AND ($5='' OR edge.relationship_id=NULLIF($5,'')::uuid)
		ORDER BY peer.id`, append(args, source.id, relationshipID)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	links := make([]issues.RelationshipView, 0)
	for rows.Next() {
		var record relationshipRecord
		var peer relationshipEndpoint
		if err := rows.Scan(&record.id, &record.pair.First, &record.pair.Second, &record.pair.Kind, &record.version,
			&peer.id, &peer.project, &peer.summary); err != nil {
			return nil, err
		}
		link, err := projectRelationshipView(record, source, peer)
		if err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func readRelationshipForRemoval(ctx context.Context, tx pgx.Tx, cte string, args []any, issueID, relationshipID string) (issues.RelationshipView, error) {
	source, err := readRelationshipEndpoint(ctx, tx, cte, args, issueID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	links, err := readRelationshipViews(ctx, tx, cte, args, source, relationshipID)
	if err != nil {
		return issues.RelationshipView{}, err
	}
	if len(links) != 1 {
		return issues.RelationshipView{}, issues.ErrRelationshipUnavailable
	}
	if !source.mayWrite() {
		return issues.RelationshipView{}, issues.ErrRelationshipForbidden
	}
	return links[0], nil
}

func projectRelationshipView(record relationshipRecord, source, peer relationshipEndpoint) (issues.RelationshipView, error) {
	kind, ok := record.pair.KindAt(source.id)
	if !ok {
		return issues.RelationshipView{}, issues.ErrIssueProjection
	}
	return issues.RelationshipView{
		ID: record.id, IssueID: source.id, ProjectID: source.project, PeerIssueID: peer.id,
		PeerProjectID: peer.project, PeerSummary: peer.summary, Kind: kind, Version: record.version,
	}, nil
}
