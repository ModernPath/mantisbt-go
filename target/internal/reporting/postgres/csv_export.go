package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const csvExportBatchSize = 500

// CSVRow holds the exportable fields for one authorized issue row.
// UR-299-0 / SR-361-0
type CSVRow struct {
	ID      string
	Project string
	Summary string
	Status  string
}

// ExportCSV verifies export permission separately from read permission and streams
// all matching authorized rows in deterministic order across 500-row batches from
// one RepeatableRead snapshot.
// SR-361-0
func (r *QueueReader) ExportCSV(ctx context.Context, req reporting.Request, emit func([]CSVRow) error) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if req.Project != "" {
		if _, err := r.access.Project(ctx, tx, req.Actor, req.Project); err != nil {
			return err
		}
	}
	var canExport bool
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(
			COALESCE(m.role_level, g.role_level) IN (10,25,40,55,70)
			AND COALESCE(p.export_threshold, 25) IN (10,25,40,55,70)
			AND COALESCE(m.role_level, g.role_level) >= COALESCE(p.export_threshold, 25),
			false
		)
		FROM (SELECT $1::text AS actor, $2::text AS scope) request
		LEFT JOIN project_actor_roles g ON g.actor_id = request.actor
		LEFT JOIN project_members m ON m.actor_id = request.actor AND m.project_id = NULLIF(request.scope, '')::uuid
		LEFT JOIN workspace_filter_policies p ON p.scope = request.scope`, req.Actor, req.Project).Scan(&canExport)
	if err != nil {
		return err
	}
	if !canExport {
		return reporting.ErrExportForbidden
	}
	cte, args, err := r.access.List(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return err
	}
	filter, err := r.readFilter(ctx, tx, req, len(args)+1)
	if err != nil {
		return err
	}
	from := queueSources
	if filter.Where != "" {
		from += " WHERE " + filter.Where
	}
	baseArgs := append(args, filter.Args...)
	limitIdx := len(baseArgs) + 1
	offsetIdx := len(baseArgs) + 2
	sqlQuery := fmt.Sprintf(`%s
		SELECT i.id::text, i.project_name, i.summary, i.status
		%s
		ORDER BY i.updated_at DESC, i.id ASC
		LIMIT $%d OFFSET $%d`, cte, from, limitIdx, offsetIdx)

	for offset := 0; ; offset += csvExportBatchSize {
		queryArgs := append(append([]any{}, baseArgs...), csvExportBatchSize, offset)
		rows, err := tx.Query(ctx, sqlQuery, queryArgs...)
		if err != nil {
			return err
		}
		batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[CSVRow])
		if err != nil {
			return err
		}
		if len(batch) > 0 {
			if err := emit(batch); err != nil {
				return err
			}
		}
		if len(batch) < csvExportBatchSize {
			break
		}
	}
	return tx.Commit(ctx)
}
