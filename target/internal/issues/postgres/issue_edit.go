package postgres

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

var errIssueWriteProjectChanged = errors.New("issue owning project changed during admission")

type issueWriteState struct {
	issueID, projectID                      string
	role                                    *projects.Role
	revision                                int64
	summary, description, steps, additional string
	assignee                                *string
	priority                                int
	status                                  string
	reporter, resolution                    string
	numericResolution                       *int
	numericStatus                           *int
}

// Epic 942 W2/W3: guard actor, handler and owning project before evaluating current
// authority. Share the issue row lock with note and attachment operations.
func (r *IssueReader) lockIssueWrite(ctx context.Context, tx pgx.Tx, actor, issueID, handler string) (issueWriteState, error) {
	var state issueWriteState
	var projectID string
	if err := tx.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id=$1::uuid`, issueID).Scan(&projectID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return state, issues.ErrIssueUnavailable
		}
		return state, err
	}
	actors := []string{actor}
	if handler != "" && handler != actor {
		actors = append(actors, handler)
	}
	slices.Sort(actors)
	const guard = `SELECT pg_advisory_xact_lock_shared(issue_attachment_authorization_key(current_schema(), $1, $2))`
	for _, id := range actors {
		if _, err := tx.Exec(ctx, guard, "actor", id); err != nil {
			return state, err
		}
	}
	if _, err := tx.Exec(ctx, guard, "project", projectID); err != nil {
		return state, err
	}

	cte, args, err := r.AuthorizedIssues(ctx, tx, actor, "", issues.ReadDetail)
	if err != nil {
		return state, err
	}
	var lockedProject string
	err = tx.QueryRow(ctx, cte+`SELECT parent.project_id::text FROM issues parent
		JOIN authorized_issues visible ON visible.id=parent.id
		WHERE parent.id=$4::uuid FOR UPDATE OF parent`, append(args, issueID)...).Scan(&lockedProject)
	if errors.Is(err, pgx.ErrNoRows) {
		return state, issues.ErrIssueUnavailable
	}
	if err != nil {
		return state, err
	}
	if lockedProject != projectID {
		return state, errIssueWriteProjectChanged
	}

	cte, args, err = r.AuthorizedIssues(ctx, tx, actor, projectID, issues.ReadDetail)
	if err != nil {
		return state, err
	}
	err = tx.QueryRow(ctx, cte+`SELECT id::text, project_id::text, read_role, write_revision,
		summary, description, steps, additional_information, assignee_id, priority, status, legacy_status, reporter_id, resolution, legacy_resolution
		FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(
		&state.issueID, &state.projectID, &state.role, &state.revision, &state.summary, &state.description,
		&state.steps, &state.additional, &state.assignee, &state.priority, &state.status, &state.numericStatus, &state.reporter, &state.resolution, &state.numericResolution)
	if errors.Is(err, pgx.ErrNoRows) {
		err = issues.ErrIssueUnavailable
	}
	return state, err
}

func (r *IssueReader) EditIssue(ctx context.Context, actor string, draft issues.IssueEditDraft) (issues.IssueEditResult, error) {
	return r.EditIssueConditional(ctx, actor, draft, nil)
}

// EditIssueConditional serializes an optional precheck against the locked issue row
// before applying the update in the same transaction (Epic 942 N4).
func (r *IssueReader) EditIssueConditional(ctx context.Context, actor string, draft issues.IssueEditDraft, precheck func(issues.Details) error) (issues.IssueEditResult, error) {
	if actor == "" {
		return issues.IssueEditResult{}, issues.ErrIssueUnavailable
	}
	if err := draft.Validate(); err != nil {
		return issues.IssueEditResult{}, err
	}
	for range 2 {
		result, err := r.editIssue(ctx, actor, draft, precheck)
		if !errors.Is(err, errIssueWriteProjectChanged) {
			return result, err
		}
	}
	return issues.IssueEditResult{}, issues.ErrIssueEditStale
}

func (r *IssueReader) editIssue(ctx context.Context, actor string, draft issues.IssueEditDraft, precheck func(issues.Details) error) (issues.IssueEditResult, error) {
	var result issues.IssueEditResult
	policies, ok := r.projects.(projects.IssueWritePolicies)
	if !ok {
		return result, issues.ErrIssueEditForbidden
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return result, err
	}
	defer rollbackNoteTransaction(tx)
	handler := val(draft.Assignee)
	state, err := r.lockIssueWrite(ctx, tx, actor, draft.IssueID, handler)
	if err != nil {
		return result, err
	}
	if precheck != nil {
		current, readErr := r.ReadDetails(ctx, tx, actor, "", draft.IssueID)
		if readErr != nil {
			return result, readErr
		}
		if err := precheck(current); err != nil {
			return result, err
		}
	}
	policy, err := policies.IssueWritePolicy(ctx, tx, state.projectID)
	if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
		return result, issues.ErrIssueEditForbidden
	}
	if err != nil {
		return result, err
	}
	status, ok := policy.CurrentStatus(state.status, state.numericStatus)
	if !ok || state.role == nil || !state.role.Valid() ||
		(draft.HasFields() && *state.role < policy.UpdateThreshold) ||
		(draft.Assignee != nil && *state.role < policy.AssignThreshold) ||
		(!policy.Precedes(status.Code, policy.ReadOnlyStatus) && *state.role < policy.ReadOnlyOverride) {
		return result, issues.ErrIssueEditForbidden
	}
	if state.revision != draft.Revision {
		return result, issues.ErrIssueEditStale
	}
	if draft.Priority != nil && !policy.AllowsPriority(*draft.Priority) {
		return result, issues.ErrInvalidIssueEdit
	}
	if handler != "" {
		if err := r.checkIssueHandler(ctx, tx, state.projectID, handler, policy.HandleThreshold); err != nil {
			return result, err
		}
	}
	changed := state
	applyEdit(&changed, draft)
	if state.assignee == nil && changed.assignee != nil && policy.AutoAssign && policy.Precedes(status.Code, policy.AssignedStatus) &&
		policy.AllowsTransition(status.Code, policy.AssignedStatus) {
		if assigned, found := policy.Status(policy.AssignedStatus); found {
			changed.status, changed.numericStatus = assigned.Key, &assigned.Code
		}
	}
	result = issues.IssueEditResult{ProjectID: state.projectID, Revision: state.revision}
	fields, bodies := issueEditChanges(state, changed)
	if len(fields) == 0 && len(bodies) == 0 {
		return result, tx.Commit(ctx)
	}
	var changedAt time.Time
	err = tx.QueryRow(ctx, `UPDATE issues SET summary=$2,description=$3,steps=$4,additional_information=$5,
		priority=$6,assignee_id=$7,status=$8,legacy_status=$9,write_revision=write_revision+1,updated_at=clock_timestamp()
		WHERE id=$1::uuid RETURNING write_revision,updated_at`, changed.issueID, changed.summary, changed.description,
		changed.steps, changed.additional, changed.priority, changed.assignee, changed.status, changed.numericStatus).Scan(&result.Revision, &changedAt)
	if err != nil {
		return issues.IssueEditResult{}, err
	}
	if err := appendIssueChange(ctx, tx, changed.issueID, result.Revision, actor, changedAt, fields, bodies, "issue_edited"); err != nil {
		return issues.IssueEditResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.IssueEditResult{}, err
	}
	return result, nil
}

func (r *IssueReader) checkIssueHandler(ctx context.Context, tx pgx.Tx, projectID, handler string, threshold projects.Role) error {
	if username, enabled := r.profiles.Username(handler); !enabled || username == "" {
		return issues.ErrIssueHandlerUnavailable
	}
	access, err := r.projects.ReadAccess(ctx, tx, handler, projectID)
	if err != nil {
		return err
	}
	for _, entry := range access {
		if entry.Project.ID == projectID && entry.Role != nil && entry.Role.Valid() && *entry.Role >= threshold {
			return nil
		}
	}
	return issues.ErrIssueHandlerUnavailable
}

func val(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func applyEdit(state *issueWriteState, draft issues.IssueEditDraft) {
	if draft.Summary != nil {
		state.summary = *draft.Summary
	}
	if draft.Description != nil {
		state.description = *draft.Description
	}
	if draft.Steps != nil {
		state.steps = *draft.Steps
	}
	if draft.Additional != nil {
		state.additional = *draft.Additional
	}
	if draft.Priority != nil {
		state.priority = *draft.Priority
	}
	if draft.Assignee != nil {
		state.assignee = draft.Assignee
		if *draft.Assignee == "" {
			state.assignee = nil
		}
	}
}

type issueChangeValue struct {
	Previous any `json:"previous"`
	Edited   any `json:"edited"`
}

func issueEditChanges(before, after issueWriteState) (map[string]issueChangeValue, map[string]issueChangeValue) {
	fields := make(map[string]issueChangeValue)
	bodies := make(map[string]issueChangeValue)
	addIssueChange(fields, "summary", before.summary, after.summary)
	addIssueChange(fields, "priority", before.priority, after.priority)
	if val(before.assignee) != val(after.assignee) {
		fields["assignee"] = issueChangeValue{before.assignee, after.assignee}
	}
	addIssueChange(fields, "status", before.status, after.status)
	addIssueChange(bodies, "description", before.description, after.description)
	addIssueChange(bodies, "steps_to_reproduce", before.steps, after.steps)
	addIssueChange(bodies, "additional_information", before.additional, after.additional)
	return fields, bodies
}

func addIssueChange[T cmp.Ordered](values map[string]issueChangeValue, key string, before, after T) {
	if before != after {
		values[key] = issueChangeValue{before, after}
	}
}

func appendIssueChange(ctx context.Context, tx pgx.Tx, issueID string, revision int64, actor string, at time.Time,
	fields, bodies map[string]issueChangeValue, event string) error {
	if _, err := tx.Exec(ctx, `SELECT append_issue_change($1::uuid,$2,$3,$4,$5::jsonb,$6::jsonb)`,
		issueID, revision, actor, at, fields, bodies); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id,actor_id,event_type,created_at)
		VALUES ($1::uuid,$2,$3,$4)`, issueID, actor, event, at)
	return err
}
