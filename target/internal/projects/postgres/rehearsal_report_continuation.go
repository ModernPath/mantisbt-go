package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/projects"
)

// ReportChoicesIn applies ordinary Projects visibility and the report form's
// project/category rules. The rehearsal-only ancestry table models nested scopes.
func (r *Reader) ReportChoicesIn(ctx context.Context, tx pgx.Tx, actor string) ([]projects.ReportChoice, error) {
	rows, err := tx.Query(ctx, `WITH RECURSIVE visible_projects AS MATERIALIZED (
		SELECT p.id,p.name,p.initial_status IS NOT NULL AND p.initial_resolution IS NOT NULL
			AND p.initial_visibility IS NOT NULL AND EXISTS (
				SELECT 1 FROM project_categories c WHERE c.project_id=p.id AND c.enabled AND c.default_handler_id IS NULL
			) AS reportable
		FROM projects p WHERE `+visible+`
	), ancestors(start_id,current_id,visited) AS (
		SELECT p.id,p.id,ARRAY[p.id] FROM visible_projects p WHERE p.reportable
		UNION ALL
		SELECT a.start_id, parent.id, a.visited || parent.id FROM ancestors a
		JOIN report_rehearsal_project_parents edge ON edge.project_id=a.current_id
		JOIN visible_projects parent ON parent.id=edge.parent_id
		WHERE NOT parent.id=ANY(a.visited) AND cardinality(a.visited)<32
	), roots AS (
		SELECT a.start_id,a.current_id FROM ancestors a
		WHERE NOT EXISTS (SELECT 1 FROM report_rehearsal_project_parents edge WHERE edge.project_id=a.current_id)
	)
	SELECT p.id::text,p.name,COALESCE(roots.current_id::text,''),
		NOT EXISTS (SELECT 1 FROM ancestors child WHERE child.current_id=p.id AND child.start_id<>p.id)
	FROM visible_projects p LEFT JOIN roots ON roots.start_id=p.id
	WHERE p.reportable ORDER BY p.name COLLATE "C",p.id`, actor)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (projects.ReportChoice, error) {
		var choice projects.ReportChoice
		err := row.Scan(&choice.ID, &choice.Name, &choice.TopLevelID, &choice.Leaf)
		return choice, err
	})
}
