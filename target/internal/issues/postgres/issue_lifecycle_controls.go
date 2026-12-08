package postgres

import (
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// Project only enabled ordinary and Reopen controls. The writer applies the same
// decision after acquiring the issue and policy guards.
func issueLifecycleControls(policy projects.IssueWritePolicy, actor string, state issueWriteState) *issues.IssueLifecycleControls {
	if state.role == nil || !state.role.Valid() {
		return nil
	}
	status, knownStatus := policy.CurrentStatus(state.status, state.numericStatus)
	resolution, knownResolution := policy.Lifecycle.CurrentResolution(state.resolution, state.numericResolution)
	if !knownStatus || !knownResolution {
		return nil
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
	for _, action := range []struct {
		kind  issues.LifecycleAction
		label string
	}{
		{issues.ResolveIssue, "Resolve issue"},
		{issues.CloseIssue, "Close issue"},
		{issues.ReopenIssue, "Reopen issue"},
	} {
		request := issues.LifecycleRequest{Action: action.kind}
		if result, err := issues.DecideIssueTransition(resolvedPolicy, current, request, issues.LifecycleChecks{}); err == nil && result.Changed {
			controls.Options = append(controls.Options, issues.LifecycleOption{Action: request.Action, Status: result.Status, Label: action.label})
		}
	}
	if len(controls.Options) == 0 {
		return nil
	}
	return controls
}
