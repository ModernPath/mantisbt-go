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
	pool            *pgxpool.Pool
	projects        projects.IssueReadPolicies
	profiles        issues.ProfileReader
	lifecycleFields projects.LifecycleFieldRules
}

func NewIssueReader(pool *pgxpool.Pool, policies projects.IssueReadPolicies, profiles issues.ProfileReader) *IssueReader {
	fields, _ := policies.(projects.LifecycleFieldRules)
	return &IssueReader{pool: pool, projects: policies, profiles: profiles, lifecycleFields: fields}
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
	if !issues.ValidID(issueID) || (projectID != "" && !issues.ValidID(projectID)) {
		return issues.Details{}, issues.ErrIssueUnavailable
	}
	// The selected issue must still belong to the requested project, while
	// a relationship sibling can belong to another readable project.
	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return issues.Details{}, err
	}
	var detail issues.Details
	var categoryID, reporterID string
	var state issueWriteState
	var noteScope noteIssueScope
	args = append(args, issueID)
	err = tx.QueryRow(ctx, cte+`
		SELECT i.id::text, i.project_id::text, i.project_name, i.category_id::text, i.reporter_id, i.summary,
			i.description, i.steps, i.additional_information, i.status, i.resolution, i.visibility,
			i.read_role, i.write_revision, i.priority, i.assignee_id, i.legacy_status, i.legacy_resolution, `+selectNoteWritePolicy+`
		FROM authorized_issues i LEFT JOIN issue_note_policies policy ON policy.project_id=i.project_id
		WHERE i.id=$4::uuid AND (NULLIF($5, '')::uuid IS NULL OR i.project_id=NULLIF($5, '')::uuid)`,
		append(args, projectID)...).Scan(&detail.ID, &detail.Project.ID, &detail.Project.Name, &categoryID,
		&reporterID, &detail.Summary, &detail.Description, &detail.StepsToReproduce, &detail.AdditionalInformation,
		&detail.Status, &detail.Resolution, &detail.Visibility, &noteScope.role,
		&state.revision, &state.priority, &state.assignee, &state.numericStatus, &state.numericResolution,
		&noteScope.addThreshold, &noteScope.privateThreshold, &noteScope.readonlyOverride)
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
	reporter, ok := r.profiles.Username(reporterID)
	if !ok || reporter == "" {
		return issues.Details{}, issues.ErrIssueProjection
	}
	detail.Reporter = reporter
	detail.Priority = state.priority
	detail.Assignee = state.assignee
	detail.WriteRevision = state.revision
	noteScope.status = detail.Status
	detail.CanCreateNote = noteScope.authorize("public") == nil
	detail.CanCreatePrivateNote = noteScope.authorize("private") == nil
	state.role, state.projectID, state.status = noteScope.role, detail.Project.ID, detail.Status
	state.reporter, state.resolution = reporterID, detail.Resolution
	policy, err := r.readIssueWritePolicy(ctx, tx, state.projectID)
	if err != nil {
		return issues.Details{}, err
	}
	if status, ok := policy.CurrentStatus(state.status, state.numericStatus); ok {
		detail.Status = status.Key
	}
	if resolution, ok := policy.Lifecycle.CurrentResolution(state.resolution, state.numericResolution); ok {
		detail.Resolution = resolution.Key
	}
	detail.Edit, err = r.issueEditControls(ctx, tx, policy, state)
	if err != nil {
		return issues.Details{}, err
	}
	detail.Lifecycle = issueLifecycleControls(policy, actor, state)
	if r.lifecycleFields != nil && canResolveDuplicate(policy, actor, state) {
		detail.DuplicateRevision = state.revision
	}
	detail.CanManageRelationships = detail.Edit != nil && detail.Edit.CanEdit
	detail.Relationships, err = readIssueRelationships(ctx, tx, cte, args)
	if err != nil {
		return issues.Details{}, err
	}
	detail.Notes, err = r.readVisibleNotes(ctx, tx, cte, args, actor)
	if err != nil {
		return issues.Details{}, err
	}
	detail.Attachments, err = readAttachmentSummaries(ctx, tx, cte, args, actor)
	if err != nil {
		return issues.Details{}, err
	}
	detail.History, err = r.history(ctx, tx, cte, args, detail.Notes)
	if err != nil {
		return issues.Details{}, err
	}
	return detail, nil
}

func (r *IssueReader) history(ctx context.Context, tx pgx.Tx, cte string, args []any, notes []issues.Note) ([]issues.HistoryEvent, error) {
	visibleNoteIDs := make([]string, 0, len(notes))
	for _, note := range notes {
		visibleNoteIDs = append(visibleNoteIDs, note.ID)
	}
	rows, err := tx.Query(ctx, cte+`SELECT actor_id, event_type, note_id,
		occurred_at FROM (
		SELECT actor_id, event_type, '' AS note_id, created_at, id,
			CASE WHEN event_type IN ('issue_edited','issue_status_changed','issue_resolved','issue_closed',
				'issue_reopened','issue_duplicate_resolved','issue_moved') THEN created_at END AS occurred_at
		FROM issue_history
		WHERE issue_id=$4::uuid AND event_type <> 'note_deleted'
		UNION ALL
		SELECT actor_id, event_type, note_id::text, created_at, id, NULL::timestamptz FROM issue_note_activity
		WHERE issue_id=$4::uuid AND note_id=ANY($5::uuid[]) AND event_type <> 'note_deleted'
		UNION ALL
		SELECT activity.actor_id, activity.event_type, '', activity.created_at, activity.id, activity.created_at
		FROM authorized_issues i
		JOIN issue_note_activity activity ON activity.issue_id=i.id
		JOIN issue_notes note ON note.issue_id=i.id AND note.id=activity.note_id
		LEFT JOIN workspace_filter_policies note_policy ON note_policy.scope=i.project_id::text
		WHERE i.id=$4::uuid AND activity.event_type='note_deleted' AND note.retired_at IS NOT NULL
			AND (activity.actor_id=$1 OR note.author_id=$1 OR i.read_role >= `+privateNoteReadThreshold+`)
		UNION ALL
		SELECT actor_id, event_type, COALESCE(note_id::text,''), created_at, id, created_at FROM issue_attachment_activity
		WHERE issue_id=$4::uuid AND (note_id IS NULL OR note_id=ANY($5::uuid[]))
		UNION ALL
		SELECT activity.actor_id, activity.event_type, '', activity.created_at, activity.id, activity.created_at
		FROM issue_relationship_activity activity
		JOIN authorized_issues owner ON owner.id=activity.issue_id
		JOIN authorized_issues sibling ON sibling.id=activity.sibling_id
		WHERE activity.issue_id=$4::uuid
	) visible_history ORDER BY created_at, note_id, id`, append(args, visibleNoteIDs)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	history := make([]issues.HistoryEvent, 0)
	for rows.Next() {
		var event issues.HistoryEvent
		var actorID string
		if err := rows.Scan(&actorID, &event.Type, &event.NoteID, &event.OccurredAt); err != nil {
			return nil, err
		}
		actor, ok := r.profiles.Username(actorID)
		if !ok || actor == "" {
			return nil, issues.ErrIssueProjection
		}
		event.Actor = actor
		if event.OccurredAt != nil {
			occurredAt := event.OccurredAt.UTC()
			event.OccurredAt = &occurredAt
		}
		history = append(history, event)
	}
	return history, rows.Err()
}
