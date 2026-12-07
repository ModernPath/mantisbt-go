package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/formatting"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

// QueueAccess delegates every visibility and project decision to the common
// Issues and Projects readers on the current snapshot.
type QueueAccess struct {
	Project              func(context.Context, pgx.Tx, string, string) (projects.Project, error)
	List                 func(context.Context, pgx.Tx, string, string) (string, []any, error)
	Details              func(context.Context, pgx.Tx, string, string, string) (issues.Details, error)
	ImportedConversation func(context.Context, pgx.Tx, string, string) (issues.ImportedConversation, error)
	Relationships        func(context.Context, pgx.Tx, string, string) (issues.RelationshipPanel, error)
	TextFormatting       func(context.Context, pgx.Tx, string, string, ...string) (formatting.Context, error)
}

// QueueFilter is a repository-internal query extension from the typed filter
// reader. Text consists only of code-owned SQL, with values passed in Args.
type QueueFilter struct {
	Where          string
	Args           []any
	Order          string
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

const queueSources = ` FROM authorized_issues i
	LEFT JOIN projects p ON p.id=i.project_id
	LEFT JOIN project_categories c ON c.id=i.category_id AND c.project_id=i.project_id`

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
	filter, err := r.readFilter(ctx, tx, req, len(args)+1)
	if err != nil {
		return queue, err
	}
	err = tx.QueryRow(ctx, cte+`
		SELECT count(*) FILTER (WHERE status='new'),
			count(*) FILTER (WHERE status='in-progress'),
			count(*) FILTER (WHERE status='resolved') FROM authorized_issues`, args...).Scan(
		&queue.Counts.New, &queue.Counts.InProgress, &queue.Counts.Resolved)
	if err != nil {
		return queue, err
	}

	sources := queueSources
	if filter.Where != "" {
		sources += " WHERE " + filter.Where
	}
	args = append(args, filter.Args...)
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
			len(args)+1, order, sources)
		var rank int64
		err = tx.QueryRow(ctx, cte+rankSQL, append(args, req.Issue)...).Scan(&queue.Total, &rank)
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
		highlight := fmt.Sprintf(", COALESCE(extract(epoch FROM i.updated_at) > $%d::bigint, false)", len(args)+1)
		args = append(args, filter.HighlightAfter)
		statement := cte + " SELECT i.id::text, i.summary, i.project_name, i.status" + highlight + sources + " ORDER BY " + order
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
			if r.access.ImportedConversation != nil {
				conversation, err := r.access.ImportedConversation(ctx, tx, req.Actor, details.ID)
				if err != nil {
					return queue, err
				}
				queue.Conversation = &conversation
			}
			if r.access.Relationships != nil {
				relationships, err := r.access.Relationships(ctx, tx, req.Actor, details.ID)
				if err != nil {
					return queue, err
				}
				queue.Relationships = &relationships
			}
			if r.access.TextFormatting != nil {
				texts := []string{details.Description, details.StepsToReproduce, details.AdditionalInformation}
				if queue.Conversation != nil {
					for _, note := range queue.Conversation.Notes {
						texts = append(texts, note.Body)
					}
				}
				profile, err := r.access.TextFormatting(ctx, tx, req.Actor, details.Project.ID, texts...)
				if err != nil {
					return queue, err
				}
				queue.Formatting = &profile
			}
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
		filter.Limit = reporting.OrdinaryPageSize
		filter.Order = "i.created_at DESC"
	} else {
		if filter.Limit == 0 {
			filter.Limit = reporting.OrdinaryPageSize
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
