package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type CompatibilityProvider struct {
	Config       reporting.FilterConfig
	VisibleNotes string
	TagDelimiter string
	Plugins      map[string]PredicateExtension
	// ActorSortLabels is the immutable effective-name projection from Identity startup.
	ActorSortLabels map[string]string
}

func (p CompatibilityProvider) Filter(ctx context.Context, tx pgx.Tx, req reporting.Request, nextBind int) (QueueFilter, error) {
	if req.View == "" {
		where, args := ordinaryPredicate(reporting.OrdinaryFilter{Query: req.Search, Status: req.Status, Category: req.Category, Severity: req.Severity}, nextBind)
		return QueueFilter{Where: where, Args: args}, nil
	}

	filter := p.Config.Defaults(false)
	if req.Compatibility != nil {
		filter = *req.Compatibility
	} else if req.View == "working" {
		var err error
		filter, err = readWorking(ctx, tx, req.Actor, req.Project, filter)
		if err != nil {
			return QueueFilter{}, err
		}
	}
	zone := p.Config.Location
	if zone == nil {
		zone = time.UTC
	}
	where, args := buildCompatibilityPredicate(filter, req.Project, nextBind, p.VisibleNotes, p.TagDelimiter, zone, p.Plugins)
	limit := int64(filter.PageSize)
	if limit == 0 {
		limit = -1
	}
	actorLabels := "'{}'::jsonb"
	var orderArgs []any
	for _, term := range filter.Sort {
		if term.Column == "reporter_id" || term.Column == "handler_id" {
			actorLabels = fmt.Sprintf("$%d::jsonb", nextBind+len(args))
			orderArgs = []any{p.ActorSortLabels}
			break
		}
	}
	result := QueueFilter{
		Where: where, Args: args, Order: compatibleOrder(filter.Sort, actorLabels), OrderArgs: orderArgs, Limit: limit,
		Sticky: &filter.Sticky, Compatibility: &filter,
	}
	if filter.Highlight > 0 {
		clock := p.Config.Clock
		if clock == nil {
			clock = time.Now
		}
		cutoff := clock().Unix() - int64(filter.Highlight)*3600
		result.HighlightAfter = &cutoff
	}
	return result, nil
}

// ReadSummary uses the same authorized list projection and fixed snapshot as
// the workspace, with aggregates of the selected compatibility filter.
func (r *QueueReader) ReadSummary(ctx context.Context, req reporting.Request) ([]reporting.SummaryCount, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if req.Project != "" {
		if _, err := r.access.Project(ctx, tx, req.Actor, req.Project); err != nil {
			return nil, err
		}
	}
	permissions, err := filterPermissions(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return nil, err
	}
	if !permissions.Summary {
		return nil, reporting.ErrSummaryUnavailable
	}
	cte, args, err := r.access.List(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return nil, err
	}
	cte, args, err = r.projectQueueStatuses(ctx, tx, cte, args)
	if err != nil {
		return nil, err
	}
	filter, err := r.readFilter(ctx, tx, req, len(args)+1)
	if err != nil {
		return nil, err
	}
	from := queueSources
	if filter.Where != "" {
		from += " WHERE " + filter.Where
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`%s
		SELECT i.status, i.project_name,
			count(*) FILTER (WHERE i.status NOT IN ('resolved','closed')),
			count(*) FILTER (WHERE i.status='resolved'),
			count(*) FILTER (WHERE i.status='closed'),
			count(*)
		%s GROUP BY GROUPING SETS ((i.status), (i.project_id,i.project_name))
		ORDER BY i.status NULLS LAST, i.project_name, i.project_id`, cte, from), append(args, filter.Args...)...)
	if err != nil {
		return nil, err
	}
	counts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reporting.SummaryCount])
	if err != nil {
		return nil, err
	}
	return counts, tx.Commit(ctx)
}

// ReadSummaryReport computes status, project (with ID for drill-through), category,
// and severity breakdowns in one RepeatableRead snapshot.
// UR-298-0 / SR-360-0
func (r *QueueReader) ReadSummaryReport(ctx context.Context, req reporting.Request) ([]reporting.SummaryBreakdown, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if req.Project != "" {
		if _, err := r.access.Project(ctx, tx, req.Actor, req.Project); err != nil {
			return nil, err
		}
	}
	permissions, err := filterPermissions(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return nil, err
	}
	if !permissions.Summary {
		return nil, reporting.ErrSummaryUnavailable
	}
	cte, args, err := r.access.List(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return nil, err
	}
	filter, err := r.readFilter(ctx, tx, req, len(args)+1)
	if err != nil {
		return nil, err
	}
	from := queueSources
	if filter.Where != "" {
		from += " WHERE " + filter.Where
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`%s
		SELECT
			CASE
				WHEN GROUPING(i.status) = 0 THEN 'status'
				WHEN GROUPING(i.project_id) = 0 THEN 'project'
				WHEN GROUPING(i.severity) = 0 THEN 'severity'
				ELSE 'category'
			END AS dimension,
			CASE
				WHEN GROUPING(i.status) = 0 THEN i.status
				WHEN GROUPING(i.project_id) = 0 THEN i.project_id::text
				WHEN GROUPING(i.severity) = 0 THEN i.severity::text
				ELSE COALESCE(c.name, '')
			END AS key,
			CASE
				WHEN GROUPING(i.status) = 0 THEN i.status
				WHEN GROUPING(i.project_id) = 0 THEN i.project_name
				WHEN GROUPING(i.severity) = 0 THEN i.severity::text
				ELSE COALESCE(c.name, '')
			END AS label,
			count(*) FILTER (WHERE i.status NOT IN ('resolved','closed')),
			count(*) FILTER (WHERE i.status='resolved'),
			count(*) FILTER (WHERE i.status='closed'),
			count(*)
		%s
		GROUP BY GROUPING SETS ((i.status), (i.project_id, i.project_name), (c.name), (i.severity))
		ORDER BY dimension, label, key`, cte, from), append(args, filter.Args...)...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[reporting.SummaryBreakdown])
	if err != nil {
		return nil, err
	}
	return out, tx.Commit(ctx)
}
