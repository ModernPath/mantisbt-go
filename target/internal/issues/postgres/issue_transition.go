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

// ChangeIssueLifecycle runs the Epic 943 status and Reopen paths under the shared
// issue revision and write guards. Resolve and Close need separately verified checks.
func (r *IssueReader) ChangeIssueLifecycle(ctx context.Context, actor string, draft issues.IssueLifecycleDraft) (issues.IssueLifecycleWriteResult, error) {
	if actor == "" || !issues.ValidID(draft.IssueID) {
		return issues.IssueLifecycleWriteResult{}, issues.ErrIssueUnavailable
	}
	if draft.Revision < 1 {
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
	state, err := r.lockIssueWrite(ctx, tx, actor, draft.IssueID, "")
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
	// The zero checks refuse Resolve and Close until their action-specific required
	// field and dependency decisions can be verified under the shared guards.
	decision, err := issues.DecideIssueTransition(lifecyclePolicy(policy), current, draft.Request, issues.LifecycleChecks{})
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
	var changedAt time.Time
	err = tx.QueryRow(ctx, `UPDATE issues SET status=$2,legacy_status=$3,
		resolution=CASE WHEN $4 THEN $5 ELSE resolution END,
		legacy_resolution=CASE WHEN $4 THEN $6 ELSE legacy_resolution END,
		write_revision=write_revision+1,updated_at=clock_timestamp()
		WHERE id=$1::uuid RETURNING write_revision,updated_at`, state.issueID, afterStatus.Key,
		afterStatus.Code, writeResolution, afterResolution.Key, afterResolution.Code).Scan(&result.Revision, &changedAt)
	if err != nil {
		return issues.IssueLifecycleWriteResult{}, err
	}
	fields := make(map[string]issueChangeValue, 2)
	addIssueChange(fields, "status", beforeStatus.Key, afterStatus.Key)
	addIssueChange(fields, "resolution", beforeResolution.Key, afterResolution.Key)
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
