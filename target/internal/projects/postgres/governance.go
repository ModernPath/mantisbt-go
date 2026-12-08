package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

// GovernanceReader queries manageable projects from PostgreSQL on one read-only snapshot.
// SR-341-0
type GovernanceReader struct {
	pool *pgxpool.Pool
}

// NewGovernance constructs a PostgreSQL-backed project administration reader.
func NewGovernance(pool *pgxpool.Pool) *GovernanceReader {
	return &GovernanceReader{pool: pool}
}

const adminEligibilityPredicate = `
	(
		$2 = 'site_administrator'
		OR pm.role_level >= 70
		OR ($2 = 'site_manager' AND p.is_public AND pm.role_level IS NULL)
	)`

// ListManageable returns the sorted, depth-projected administration hierarchy for actorID.
// SR-341-0
func (r *GovernanceReader) ListManageable(ctx context.Context, actorID string, authority projects.SiteAuthority, sortField projects.AdminSortField, sortDir projects.AdminSortDir) ([]projects.AdminProject, error) {
	if r == nil || r.pool == nil {
		return nil, projects.ErrUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT p.id::text, p.name, p.status, p.enabled, p.is_public, COALESCE(p.parent_project_id::text, '')
		FROM projects p
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.actor_id = $1
		WHERE `+adminEligibilityPredicate, actorID, string(authority))
	if err != nil {
		return nil, projects.ErrUnavailable
	}
	defer rows.Close()

	var nodes []projects.AdminProject
	for rows.Next() {
		var node projects.AdminProject
		if err := rows.Scan(&node.ID, &node.Name, &node.Status, &node.Enabled, &node.IsPublic, &node.ParentProjectID); err != nil {
			return nil, projects.ErrUnavailable
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, projects.ErrUnavailable
	}
	return projects.ProjectAdminHierarchy(nodes, sortField, sortDir), nil
}

// LookupManageable returns one manageable project by ID or ErrAdminProjectNotFound.
// SR-341-0
func (r *GovernanceReader) LookupManageable(ctx context.Context, actorID string, authority projects.SiteAuthority, projectID string) (projects.AdminProject, error) {
	if r == nil || r.pool == nil {
		return projects.AdminProject{}, projects.ErrUnavailable
	}
	if !id.IsCanonical(projectID) {
		return projects.AdminProject{}, projects.ErrAdminProjectNotFound
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return projects.AdminProject{}, projects.ErrUnavailable
	}
	defer tx.Rollback(ctx)

	var node projects.AdminProject
	err = tx.QueryRow(ctx, `
		SELECT p.id::text, p.name, p.status, p.enabled, p.is_public, COALESCE(p.parent_project_id::text, '')
		FROM projects p
		LEFT JOIN project_members pm ON pm.project_id = p.id AND pm.actor_id = $1
		WHERE p.id = $3::uuid AND `+adminEligibilityPredicate, actorID, string(authority), projectID).
		Scan(&node.ID, &node.Name, &node.Status, &node.Enabled, &node.IsPublic, &node.ParentProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return projects.AdminProject{}, projects.ErrAdminProjectNotFound
	}
	if err != nil {
		return projects.AdminProject{}, projects.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return projects.AdminProject{}, projects.ErrUnavailable
	}
	return node, nil
}
