package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

var _ issues.IssueLifecycleWriter = (*IssueReader)(nil)

// ChangeIssueLifecycle applies the Epic 943 revision and write guards. Resolve
// and Close also require verified fields and guarded dependency admission.
func (r *IssueReader) ChangeIssueLifecycle(ctx context.Context, actor string, draft issues.IssueLifecycleDraft) (issues.IssueLifecycleWriteResult, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) {
		return issues.IssueLifecycleWriteResult{}, issues.ErrIssueUnavailable
	}
	if draft.Revision < 1 || (draft.Request.Handler != nil && !issues.ValidResolveHandler(*draft.Request.Handler)) {
		return issues.IssueLifecycleWriteResult{}, issues.ErrInvalidLifecycleAction
	}
	for range 2 {
		result, err := r.changeIssueLifecycle(ctx, actor, draft)
		if !errors.Is(err, errIssueWriteProjectChanged) {
			return result, err
		}
	}
	return issues.IssueLifecycleWriteResult{}, issues.ErrIssueLifecycleStale
}

func (r *IssueReader) changeIssueLifecycle(ctx context.Context, actor string, draft issues.IssueLifecycleDraft) (issues.IssueLifecycleWriteResult, error) {
	var result issues.IssueLifecycleWriteResult
	policies, ok := r.projects.(projects.IssueWritePolicies)
	if !ok {
		return result, issues.ErrLifecycleUnavailable
	}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return result, err
	}
	defer rollbackNoteTransaction(tx)
	fieldAction, needsFields := lifecycleFieldAction(draft.Request.Action)
	if !needsFields && len(draft.Request.Fields) > 0 {
		return result, issues.ErrInvalidLifecycleAction
	}
	var handler string
	if draft.Request.Action == issues.ResolveIssue {
		handler = val(draft.Request.Handler)
	}
	var state issueWriteState
	var children []lifecycleChild
	if needsFields && r.lifecycleFields != nil {
		state, children, err = r.lockLifecycleDependencyScope(ctx, tx, actor, draft.IssueID, handler)
	} else {
		state, err = r.lockIssueWrite(ctx, tx, actor, draft.IssueID, handler)
	}
	if err != nil {
		return result, err
	}
	policy, err := policies.IssueWritePolicy(ctx, tx, state.projectID)
	if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
		return result, issues.ErrLifecycleUnavailable
	}
	if err != nil {
		return result, err
	}

	beforeStatus, knownStatus := policy.CurrentStatus(state.status, state.numericStatus)
	beforeResolution, knownResolution := policy.Lifecycle.CurrentResolution(state.resolution, state.numericResolution)
	if !knownStatus || !knownResolution {
		return result, issues.ErrLifecycleUnavailable
	}
	current := issues.LifecycleState{Status: beforeStatus.Code, Resolution: beforeResolution.Code, ActorIsReporter: state.reporter == actor}
	if state.role != nil {
		current.ActorRole = *state.role
	}
	workflow := lifecyclePolicy(policy)
	checks := issues.LifecycleChecks{}
	decision, err := issues.DecideIssueTransition(workflow, current, draft.Request, checks)
	if errors.Is(err, issues.ErrLifecycleHandler) {
		if state.revision != draft.Revision {
			return result, issues.ErrIssueLifecycleStale
		}
		if current.ActorRole < policy.AssignThreshold {
			return result, issues.ErrLifecycleForbidden
		}
		if r.profiles == nil {
			return result, issues.ErrLifecycleHandler
		}
		if handlerErr := r.checkIssueHandler(ctx, tx, state.projectID, handler, policy.HandleThreshold); handlerErr != nil {
			if errors.Is(handlerErr, issues.ErrIssueHandlerUnavailable) {
				return result, issues.ErrLifecycleHandler
			}
			return result, handlerErr
		}
		checks.Handler = issues.LifecycleAllowed
		decision, err = issues.DecideIssueTransition(workflow, current, draft.Request, checks)
	}
	if needsFields && errors.Is(err, issues.ErrLifecycleFields) {
		// Reaching the fields check means classification, action authorization,
		// resolution, and the explicit-handler guard have already passed.
		if len(draft.Request.Fields) > 0 {
			if saver, ok := r.lifecycleFields.(interface {
				SaveIssueLifecycleFieldValues(ctx context.Context, tx pgx.Tx, actor, projectID, issueID string, values map[string]string) error
			}); ok {
				if saveErr := saver.SaveIssueLifecycleFieldValues(ctx, tx, actor, state.projectID, state.issueID, draft.Request.Fields); saveErr != nil {
					return result, issues.ErrLifecycleFields
				}
			}
		}
		dependencies, fieldErr := r.checkGuardedLifecycleFields(ctx, tx, actor, state, children, policies, fieldAction, draft.Revision)
		if fieldErr != nil {
			return result, fieldErr
		}
		checks.RequiredFields, checks.Dependencies = issues.LifecycleAllowed, dependencies
		decision, err = issues.DecideIssueTransition(workflow, current, draft.Request, checks)
	}
	if err != nil {
		return result, err
	}
	if state.revision != draft.Revision {
		return result, issues.ErrIssueLifecycleStale
	}
	result = issues.IssueLifecycleWriteResult{ProjectID: state.projectID, Revision: state.revision, Transition: decision}
	if !decision.Changed {
		return result, tx.Commit(ctx)
	}

	kind := "issue_status_changed"
	switch decision.Action {
	case issues.ChangeStatus:
	case issues.ResolveIssue:
		kind = "issue_resolved"
	case issues.CloseIssue:
		kind = "issue_closed"
	case issues.ReopenIssue:
		kind = "issue_reopened"
	default:
		return issues.IssueLifecycleWriteResult{}, issues.ErrLifecycleUnavailable
	}
	afterStatus, knownStatus := policy.Status(decision.Status)
	afterResolution, knownResolution := policy.Lifecycle.Resolution(decision.Resolution)
	if !knownStatus || !knownResolution {
		return issues.IssueLifecycleWriteResult{}, issues.ErrLifecycleUnavailable
	}
	writeResolution := decision.Action == issues.ReopenIssue || beforeResolution.Code != afterResolution.Code
	fields := make(map[string]issueChangeValue, 3)
	addIssueChange(fields, "status", beforeStatus.Key, afterStatus.Key)
	addIssueChange(fields, "resolution", beforeResolution.Key, afterResolution.Key)
	update := `UPDATE issues SET status=$2,legacy_status=$3,
		resolution=CASE WHEN $4 THEN $5 ELSE resolution END,
		legacy_resolution=CASE WHEN $4 THEN $6 ELSE legacy_resolution END,
		write_revision=write_revision+1,updated_at=clock_timestamp()`
	args := []any{state.issueID, afterStatus.Key, afterStatus.Code, writeResolution, afterResolution.Key, afterResolution.Code}
	if decision.Handler != nil && val(decision.Handler) != val(state.assignee) {
		update += `,assignee_id=$7`
		args = append(args, *decision.Handler)
		fields["assignee"] = issueChangeValue{state.assignee, decision.Handler}
	}
	var changedAt time.Time
	err = tx.QueryRow(ctx, update+` WHERE id=$1::uuid RETURNING write_revision,updated_at`, args...).Scan(&result.Revision, &changedAt)
	if err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	if err := appendIssueChange(ctx, tx, state.issueID, result.Revision, actor, changedAt, fields, nil, kind); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	if _, err := tx.Exec(ctx, `SELECT append_issue_lifecycle_event($1::uuid,$2,$3)`, state.issueID, result.Revision, kind); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	return result, nil
}

// checkGuardedLifecycleFields is called once action, policy and any handler
// have been admitted, under the owning issue and outgoing dependency guards.
func (r *IssueReader) checkGuardedLifecycleFields(ctx context.Context, tx pgx.Tx, actor string, state issueWriteState,
	children []lifecycleChild, policies projects.IssueWritePolicies, action projects.LifecycleFieldAction, revision int64,
) (issues.LifecycleDecision, error) {
	if r.lifecycleFields == nil {
		return issues.LifecycleUnverified, issues.ErrLifecycleFields
	}
	if state.revision != revision {
		return issues.LifecycleUnverified, issues.ErrIssueLifecycleStale
	}
	fields, err := r.lifecycleFields.CheckLifecycleFields(ctx, tx, actor, state.projectID, state.issueID, action)
	if err != nil {
		return issues.LifecycleUnverified, err
	}
	if fields != projects.LifecycleFieldsAllowed {
		return issues.LifecycleUnverified, issues.ErrLifecycleFields
	}
	return checkLifecycleDependencies(ctx, tx, policies, state.issueID, children)
}

func lifecycleFieldAction(action issues.LifecycleAction) (projects.LifecycleFieldAction, bool) {
	switch action {
	case issues.ResolveIssue:
		return projects.LifecycleFieldsResolve, true
	case issues.CloseIssue:
		return projects.LifecycleFieldsClose, true
	default:
		return "", false
	}
}

func lifecyclePolicy(policy projects.IssueWritePolicy) issues.LifecyclePolicy {
	lifecycle := policy.Lifecycle
	return issues.LifecyclePolicy{
		Workflow: policy, SubmitStatus: lifecycle.SubmitStatus, ResolvedStatus: lifecycle.ResolvedStatus,
		ClosedStatus: lifecycle.ClosedStatus, ReopenStatus: lifecycle.ReopenStatus, ReadOnlyStatus: policy.ReadOnlyStatus,
		StatusThreshold: lifecycle.StatusThreshold, ReportThreshold: lifecycle.ReportThreshold,
		ReopenThreshold: lifecycle.ReopenThreshold, ReadOnlyOverride: policy.ReadOnlyOverride,
		TargetStatusThresholds: lifecycle.TargetStatusThresholds, ResolutionOrder: lifecycle.ResolutionOrder,
		FixedResolution: lifecycle.FixedResolution, ReopenResolution: lifecycle.ReopenResolution,
		AllowReporterClose: lifecycle.AllowReporterClose, AllowReporterReopen: lifecycle.AllowReporterReopen,
		AllowUnresolvedChildren: lifecycle.AllowUnresolvedChildren,
	}
}
