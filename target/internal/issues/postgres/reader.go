package postgres

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

type IssueReader struct {
	pool       *pgxpool.Pool
	projects   projects.IssueReadPolicies
	profiles   issues.ProfileReader
	historical HistoricalActors
}

type HistoricalActors interface {
	Labels(context.Context, pgx.Tx, []string) (map[string]string, error)
}

func NewIssueReader(pool *pgxpool.Pool, policies projects.IssueReadPolicies, profiles issues.ProfileReader) *IssueReader {
	return &IssueReader{pool: pool, projects: policies, profiles: profiles}
}

// SetHistoricalActors wires the Identity display projection when the service starts.
func (r *IssueReader) SetHistoricalActors(actors HistoricalActors) {
	r.historical = actors
}

type readAccessRow struct {
	ProjectID        string         `json:"project_id"`
	ProjectName      string         `json:"project_name"`
	Role             *projects.Role `json:"read_role"`
	PrivateThreshold *int16         `json:"private_threshold"`
	Limited          bool           `json:"limited"`
	ReporterOnly     bool           `json:"reporter_only"`
}

// SR-327-0: all issue read views start at the same authorized relation.
// $1 is the verified actor, $2 the optional project scope, and $3 the Projects policy projection.
const authorizedIssues = `WITH authorized_issues AS (
	SELECT i.*, access.project_name, access.read_role
	FROM issues i
	JOIN jsonb_to_recordset($3::jsonb) AS access(
		project_id uuid, project_name text, read_role smallint,
		private_threshold smallint, limited boolean, reporter_only boolean
	) ON access.project_id=i.project_id
	WHERE (NULLIF($2, '')::uuid IS NULL OR i.project_id=NULLIF($2, '')::uuid)
	AND (
		i.visibility='public' OR (
			i.visibility='private' AND (
				i.reporter_id=$1 OR access.read_role >= access.private_threshold
			)
		)
	)
	AND (
		NOT access.limited OR i.reporter_id=$1 OR (
			NOT access.reporter_only AND (i.assignee_id=$1 OR EXISTS (
				SELECT 1 FROM issue_monitors monitor WHERE monitor.issue_id=i.id AND monitor.actor_id=$1
			))
		)
	)
)`

// AuthorizedIssues prepares the relation that callers use for rows, counts and details
// in their existing read-only, repeatable-read transaction.
func (r *IssueReader) AuthorizedIssues(ctx context.Context, tx pgx.Tx, actor, projectID string, mode issues.ReadMode) (string, []any, error) {
	access, err := r.projects.ReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return "", nil, err
	}
	rows := make([]readAccessRow, 0, len(access))
	for _, item := range access {
		row := readAccessRow{ProjectID: item.Project.ID, ProjectName: item.Project.Name, Role: item.Role}
		if item.Policy != nil {
			row.PrivateThreshold = &item.Policy.Private
			row.Limited = int16(*item.Role) < item.Policy.Limited
			row.ReporterOnly = mode == issues.ReadList && item.Policy.Mode == projects.LimitedViewReporter
		}
		rows = append(rows, row)
	}
	params, err := json.Marshal(rows)
	if err != nil {
		return "", nil, err
	}
	return authorizedIssues, []any{actor, projectID, params}, nil
}

// ReadIssue reads data and authorization in a single snapshot (EC-4, SR-327-0).
func (r *IssueReader) ReadIssue(ctx context.Context, actor, issueID string) (issues.Details, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issues.Details{}, err
	}
	defer tx.Rollback(ctx)
	detail, err := r.ReadDetails(ctx, tx, actor, "", issueID)
	if err != nil {
		return issues.Details{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.Details{}, err
	}
	return detail, nil
}

// ReadDetails supports the workspace inspector in the same snapshot as its queue.
func (r *IssueReader) ReadDetails(ctx context.Context, tx pgx.Tx, actor, projectID, issueID string) (issues.Details, error) {
	if !issues.ValidID(issueID) {
		return issues.Details{}, issues.ErrIssueUnavailable
	}
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, projectID, issues.ReadDetail)
	if err != nil {
		return issues.Details{}, err
	}
	var detail issues.Details
	var categoryID, reporterID string
	args = append(args, issueID)
	err = tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, i.project_name, i.category_id::text, i.reporter_id, i.summary,
			i.description, i.steps, i.additional_information, i.status, i.resolution, i.visibility
		FROM authorized_issues i
		WHERE i.id=$4::uuid`, args...).Scan(&detail.ID, &detail.Project.ID, &detail.Project.Name, &categoryID,
		&reporterID, &detail.Summary, &detail.Description, &detail.StepsToReproduce, &detail.AdditionalInformation,
		&detail.Status, &detail.Resolution, &detail.Visibility)
	if errors.Is(err, pgx.ErrNoRows) {
		return issues.Details{}, issues.ErrIssueUnavailable
	}
	if err != nil {
		return issues.Details{}, err
	}

	detail.Category, err = r.projects.CategoryName(ctx, tx, detail.Project.ID, categoryID)
	if err != nil || detail.Category == "" {
		return issues.Details{}, issues.ErrIssueProjection
	}
	events, err := readHistory(ctx, tx, issueID)
	if err != nil {
		return issues.Details{}, err
	}
	labels, err := r.historicalLabels(ctx, tx, reporterID, events)
	if err != nil {
		return issues.Details{}, err
	}
	reporter, ok := r.displayName(labels, reporterID)
	if !ok || reporter == "" {
		return issues.Details{}, issues.ErrIssueProjection
	}
	detail.Reporter = reporter
	detail.History = make([]issues.HistoryEvent, 0, len(events))
	for _, event := range events {
		label, ok := r.displayName(labels, event.actorID)
		if !ok || label == "" {
			return issues.Details{}, issues.ErrIssueProjection
		}
		detail.History = append(detail.History, issues.HistoryEvent{Type: event.eventType, Actor: label})
	}
	return detail, nil
}

type storedEvent struct {
	actorID   string
	eventType string
}

func readHistory(ctx context.Context, tx pgx.Tx, issueID string) ([]storedEvent, error) {
	rows, err := tx.Query(ctx, `SELECT actor_id, event_type FROM issue_history
		WHERE issue_id=$1::uuid ORDER BY created_at, id`, issueID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := make([]storedEvent, 0)
	for rows.Next() {
		var event storedEvent
		if err := rows.Scan(&event.actorID, &event.eventType); err != nil {
			return nil, err
		}
		history = append(history, event)
	}
	return history, rows.Err()
}

func (r *IssueReader) historicalLabels(ctx context.Context, tx pgx.Tx, reporterID string, events []storedEvent) (map[string]string, error) {
	if r.historical == nil {
		return nil, nil
	}
	actors := []string{reporterID}
	seen := map[string]bool{reporterID: true}
	for _, event := range events {
		if !seen[event.actorID] {
			actors = append(actors, event.actorID)
			seen[event.actorID] = true
		}
	}
	return r.historical.Labels(ctx, tx, actors)
}

func (r *IssueReader) displayName(labels map[string]string, actorID string) (string, bool) {
	if label, ok := labels[actorID]; ok {
		return label, true
	}
	return r.profiles.Username(actorID)
}
