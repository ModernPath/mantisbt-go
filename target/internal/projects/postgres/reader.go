package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

type Reader struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Reader { return &Reader{pool: pool} }

// SR-324-0: use the same permission predicate for enumeration, lookup and reporting.
const visible = `p.enabled AND (p.is_public OR EXISTS (
	SELECT 1 FROM project_members m WHERE m.project_id=p.id AND m.actor_id=$1
))`

func (r *Reader) List(ctx context.Context, actor string) ([]projects.Project, error) {
	if actor == "" {
		return nil, projects.ErrUnavailable
	}
	rows, err := r.pool.Query(ctx, `SELECT p.id::text, p.name FROM projects p WHERE `+visible+
		` ORDER BY p.name COLLATE "C", p.id`, actor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[projects.Project])
}

func (r *Reader) Lookup(ctx context.Context, actor, projectID string) (projects.Project, error) {
	return r.LookupIn(ctx, r.pool, actor, projectID)
}

// LookupIn applies the same project visibility rule within an existing read snapshot.
func (r *Reader) LookupIn(ctx context.Context, query projects.Query, actor, projectID string) (projects.Project, error) {
	var project projects.Project
	if actor == "" || !id.IsCanonical(projectID) {
		return project, projects.ErrUnavailable
	}
	err := query.QueryRow(ctx, `SELECT p.id::text, p.name FROM projects p WHERE `+visible+
		` AND p.id=$2::uuid`, actor, projectID).Scan(&project.ID, &project.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		err = projects.ErrUnavailable
	}
	return project, err
}
