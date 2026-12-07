package postgres

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// Project only enabled ordinary and Reopen controls. The writer applies the same
// decision after acquiring the issue and policy guards.
func (r *IssueReader) issueLifecycleControls(ctx context.Context, tx pgx.Tx, actor string, state issueWriteState) (*issues.IssueLifecycleControls, error) {
	policies, ok := r.projects.(projects.IssueWritePolicies)
	if !ok || state.role == nil || !state.role.Valid() {
		return nil, nil
	}
	policy, err := policies.IssueWritePolicy(ctx, tx, state.projectID)
	if errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	status, knownStatus := policy.CurrentStatus(state.status, state.numericStatus)
	resolution, knownResolution := policy.Lifecycle.CurrentResolution(state.resolution, state.numericResolution)
	if !knownStatus || !knownResolution {
		return nil, nil
	}
	current := issues.LifecycleState{Status: status.Code, Resolution: resolution.Code, ActorRole: *state.role,
		ActorIsReporter: state.reporter == actor}
	controls := &issues.IssueLifecycleControls{Revision: state.revision}
	resolvedPolicy := lifecyclePolicy(policy)
	for _, destination := range policy.Statuses {
		request := issues.LifecycleRequest{Action: issues.ChangeStatus, Status: &destination.Code}
		if result, err := issues.DecideIssueTransition(resolvedPolicy, current, request, issues.LifecycleChecks{}); err == nil && result.Changed {
			label := strings.ReplaceAll(destination.Key, "-", " ")
			if destination.Key == "in-progress" {
				label = "assigned"
			}
			controls.Options = append(controls.Options, issues.LifecycleOption{Action: request.Action, Status: destination.Code, Label: "Change status to " + label})
		}
	}
	request := issues.LifecycleRequest{Action: issues.ReopenIssue}
	if result, err := issues.DecideIssueTransition(resolvedPolicy, current, request, issues.LifecycleChecks{}); err == nil && result.Changed {
		controls.Options = append(controls.Options, issues.LifecycleOption{Action: request.Action, Status: result.Status, Label: "Reopen issue"})
	}
	if len(controls.Options) == 0 {
		return nil, nil
	}
	return controls, nil
}
