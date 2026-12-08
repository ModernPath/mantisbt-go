package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

// QueueAccess delegates every visibility and project decision to the common
// Issues and Projects readers on the current snapshot.
type QueueAccess struct {
	Project          func(context.Context, pgx.Tx, string, string) (projects.Project, error)
	List             func(context.Context, pgx.Tx, string, string) (string, []any, error)
	Details          func(context.Context, pgx.Tx, string, string, string) (issues.Details, error)
	IssueWritePolicy func(context.Context, projects.Query, string) (projects.IssueWritePolicy, error)
}

// QueueFilter is a repository-internal query extension from the typed filter
// reader. Text consists only of code-owned SQL, with values passed in Args.
type QueueFilter struct {
	Where          string
	Args           []any
	Order          string
	OrderArgs      []any
	Limit          int64
	Sticky         *bool
	Compatibility  *reporting.CompatibilityFilter
	HighlightAfter *int64
}

type FilterProvider interface {
	Filter(context.Context, pgx.Tx, reporting.Request, int) (QueueFilter, error)
}

type QueueReader struct {
	pool   *pgxpool.Pool
	access QueueAccess
	filter FilterProvider
}

func NewQueue(pool *pgxpool.Pool, access QueueAccess, filter FilterProvider) *QueueReader {
	return &QueueReader{pool: pool, access: access, filter: filter}
}

const queueSources = ` FROM queue_issues i
	LEFT JOIN projects p ON p.id=i.project_id
	LEFT JOIN project_categories c ON c.id=i.category_id AND c.project_id=i.project_id`

type queueStatusIdentity struct {
	Key    string `json:"key"`
	Code   int    `json:"code"`
	Bucket string `json:"bucket,omitempty"`
}

type queueIssuePolicy struct {
	Statuses    []queueStatusIdentity `json:"statuses"`
	Resolutions []queueStatusIdentity `json:"resolutions"`
}

func queuePolicy(policy projects.IssueWritePolicy) queueIssuePolicy {
	result := queueIssuePolicy{
		Statuses:    make([]queueStatusIdentity, 0, len(policy.Statuses)),
		Resolutions: make([]queueStatusIdentity, 0, len(policy.Lifecycle.ResolutionOrder)),
	}
	resolved, _ := policy.Rank(policy.Lifecycle.ResolvedStatus)
	closed, _ := policy.Rank(policy.Lifecycle.ClosedStatus)
	for rank, status := range policy.Statuses {
		row := queueStatusIdentity{Key: status.Key, Code: status.Code}
		switch {
		case rank < resolved && status.Key == "new":
			row.Bucket = "new"
		case rank < resolved:
			row.Bucket = "in-progress"
		case rank < closed:
			row.Bucket = "resolved"
		}
		result.Statuses = append(result.Statuses, row)
	}
	for _, code := range policy.Lifecycle.ResolutionOrder {
		result.Resolutions = append(result.Resolutions, queueStatusIdentity{Key: policy.Lifecycle.ResolutionKeys[code], Code: code})
	}
	return result
}

// Epic 943 S3. Derive rows and counters from the same owning-project status
// projection. A persisted numeric value is authoritative for imported issues.
func (r *QueueReader) projectQueueStatuses(ctx context.Context, tx pgx.Tx, authorized string, args []any) (string, []any, error) {
	defaultPolicy := projects.DefaultIssueWritePolicy()
	policies := map[string]queueIssuePolicy{"": queuePolicy(defaultPolicy)}
	if r.access.IssueWritePolicy != nil {
		rows, err := tx.Query(ctx, authorized+` SELECT DISTINCT project_id::text FROM authorized_issues`, args...)
		if err != nil {
			return "", nil, err
		}
		owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", nil, err
		}
		for _, owner := range owners {
			policy, err := r.access.IssueWritePolicy(ctx, tx, owner)
			if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
				// Preserve All and exact imported numeric filters without guessing a bucket.
				policies[owner] = queueIssuePolicy{Statuses: []queueStatusIdentity{}, Resolutions: []queueStatusIdentity{}}
				continue
			}
			if err != nil {
				return "", nil, err
			}
			policies[owner] = queuePolicy(policy)
		}
	}
	payload, err := json.Marshal(policies)
	if err != nil {
		return "", nil, err
	}
	binding := fmt.Sprintf("$%d::jsonb", len(args)+1)
	projection := fmt.Sprintf(`, queue_policies AS (
		SELECT * FROM jsonb_each(%[1]s) AS policy(project_id, rules)
	), queue_statuses AS (
		SELECT p.project_id, s.key, s.code, s.bucket FROM queue_policies p
		CROSS JOIN LATERAL jsonb_to_recordset(p.rules->'statuses') AS s(key text, code int, bucket text)
	), queue_resolutions AS (
		SELECT p.project_id, r.key, r.code FROM queue_policies p
		CROSS JOIN LATERAL jsonb_to_recordset(p.rules->'resolutions') AS r(key text, code int)
	), queue_issues AS (
		SELECT i.*, COALESCE(s.key, i.status) AS queue_status, s.bucket AS queue_status_bucket,
			COALESCE(i.legacy_status, s.code) AS queue_status_code,
			COALESCE(i.legacy_resolution, r.code) AS queue_resolution_code
		FROM authorized_issues i
		LEFT JOIN queue_policies p ON p.project_id=i.project_id::text
		LEFT JOIN queue_statuses s ON s.project_id=COALESCE(p.project_id, '')
			AND CASE WHEN i.legacy_status IS NOT NULL THEN s.code=i.legacy_status ELSE s.key=i.status END
		LEFT JOIN queue_resolutions r ON r.project_id=COALESCE(p.project_id, '')
			AND i.legacy_resolution IS NULL AND r.key=i.resolution
	)`, binding)
	return authorized + projection, append(args, payload), nil
}

// ReadQueue gets labels, counters, rows and inspector through one authorized
// read-only snapshot. SR-328-0.
func (r *QueueReader) ReadQueue(ctx context.Context, req reporting.Request) (queue reporting.Queue, err error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return queue, err
	}
	defer tx.Rollback(ctx)

	if req.Project != "" {
		queue.Project, err = r.access.Project(ctx, tx, req.Actor, req.Project)
		if err != nil {
			return queue, err
		}
	}
	queue.Settings, err = settings(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return queue, err
	}
	cte, args, err := r.access.List(ctx, tx, req.Actor, req.Project)
	if err != nil {
		return queue, err
	}
	cte, args, err = r.projectQueueStatuses(ctx, tx, cte, args)
	if err != nil {
		return queue, err
	}
	filter, err := r.readFilter(ctx, tx, req, len(args)+1)
	if err != nil {
		return queue, err
	}
	err = tx.QueryRow(ctx, cte+`
		SELECT count(*) FILTER (WHERE queue_status_bucket='new'),
			count(*) FILTER (WHERE queue_status_bucket='in-progress'),
			count(*) FILTER (WHERE queue_status_bucket='resolved') FROM queue_issues`, args...).Scan(
		&queue.Counts.New, &queue.Counts.InProgress, &queue.Counts.Resolved)
	if err != nil {
		return queue, err
	}

	sources := queueSources
	if filter.Where != "" {
		sources += " WHERE " + filter.Where
	}
	args = append(args, filter.Args...)
	orderArgs := append(args, filter.OrderArgs...)
	order := filter.Order + ", i.id DESC"
	queue.Compatibility = filter.Compatibility
	sticky := queue.Settings.Sticky
	if filter.Sticky != nil && req.View != "" {
		sticky = *filter.Sticky
	}
	if sticky {
		order = "i.sticky DESC, " + order
	}
	queue.PageSize = filter.Limit
	queue.Page = req.Page
	if queue.Page == 0 {
		queue.Page = 1
	}
	if req.View == "" && !req.ExplicitPage && req.Issue != "" {
		rankSQL := fmt.Sprintf(`
			SELECT count(*), coalesce(max(queue_rank) FILTER (WHERE id=$%d::uuid), 0)
			FROM (SELECT i.id, row_number() OVER (ORDER BY %s) AS queue_rank%s) ranked_issues`,
			len(orderArgs)+1, order, sources)
		var rank int64
		err = tx.QueryRow(ctx, cte+rankSQL, append(orderArgs, req.Issue)...).Scan(&queue.Total, &rank)
		if rank > 0 {
			queue.Page = (rank-1)/filter.Limit + 1
		}
	} else {
		err = tx.QueryRow(ctx, cte+" SELECT count(*)"+sources, args...).Scan(&queue.Total)
	}
	if err != nil {
		return queue, err
	}
	if filter.Limit == -1 && req.View != "" {
		queue.Page = 1
	} else {
		queue.Page, queue.Previous, queue.Next = reporting.ResolvePage(queue.Page, queue.Total, filter.Limit, req.View != "")
	}
	if queue.Total > 0 && (filter.Limit == -1 || queue.Page <= (queue.Total-1)/filter.Limit+1) {
		// SR-129-0: highlight is projected on returned rows and never narrows the query.
		highlight := fmt.Sprintf(", COALESCE(extract(epoch FROM i.updated_at) > $%d::bigint, false)", len(orderArgs)+1)
		args = append(orderArgs, filter.HighlightAfter)
		statement := cte + " SELECT i.id::text, i.summary, i.project_name, i.queue_status" + highlight + sources + " ORDER BY " + order
		if filter.Limit != -1 {
			offset := (queue.Page - 1) * filter.Limit
			statement += fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
			args = append(args, filter.Limit, offset)
		}
		rows, err := tx.Query(ctx, statement, args...)
		if err != nil {
			return queue, err
		}
		queue.Rows, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reporting.Row])
		if err != nil {
			return queue, err
		}
	}
	if req.Issue != "" {
		details, err := r.access.Details(ctx, tx, req.Actor, req.Project, req.Issue)
		if err != nil && !errors.Is(err, issues.ErrIssueUnavailable) {
			return queue, err
		}
		if err == nil {
			queue.Details = &details
		}
	}
	return queue, tx.Commit(ctx)
}

func (r *QueueReader) readFilter(ctx context.Context, tx pgx.Tx, req reporting.Request, nextBind int) (QueueFilter, error) {
	var filter QueueFilter
	if r.filter != nil {
		var err error
		filter, err = r.filter.Filter(ctx, tx, req, nextBind)
		if err != nil {
			return filter, err
		}
	}
	if req.View == "" {
		filter.Limit = effectiveScopedPageSize(ctx, tx, req.Project, reporting.OrdinaryPageSize)
		filter.Order = "i.created_at DESC"
		filter.OrderArgs = nil
	} else {
		if filter.Limit == 0 {
			filter.Limit = effectiveScopedPageSize(ctx, tx, req.Project, reporting.OrdinaryPageSize)
		}
		if filter.Order == "" {
			filter.Order = "i.updated_at DESC"
		}
	}
	if filter.Limit < -1 {
		return filter, errors.New("invalid configured queue page size")
	}
	return filter, nil
}

func settings(ctx context.Context, tx pgx.Tx, actor, projectID string) (reporting.Settings, error) {
	var columns []reporting.Column
	var result reporting.Settings
	err := tx.QueryRow(ctx, `SELECT columns, sticky_enabled, refresh_minutes FROM reporting_queue_settings
		WHERE actor_id=$1 AND project_id IS NOT DISTINCT FROM NULLIF($2,'')::uuid`, actor, projectID).Scan(
		&columns, &result.Sticky, &result.RefreshMinutes)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	result.Columns = columns
	return result.Normalize(), nil
}

func effectiveScopedPageSize(ctx context.Context, tx pgx.Tx, scope string, fallback int64) int64 {
	if _, err := tx.Exec(ctx, "SAVEPOINT scoped_page_size"); err != nil {
		return fallback
	}
	var pageSize int64
	err := tx.QueryRow(ctx,
		`SELECT page_size FROM scoped_reporting_settings WHERE scope IN ($1, '') ORDER BY (scope = $1) DESC LIMIT 1`,
		scope,
	).Scan(&pageSize)
	if err != nil {
		_, _ = tx.Exec(ctx, "ROLLBACK TO SAVEPOINT scoped_page_size")
		_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT scoped_page_size")
		return fallback
	}
	_, _ = tx.Exec(ctx, "RELEASE SAVEPOINT scoped_page_size")
	if pageSize <= 0 {
		return fallback
	}
	return pageSize
}
