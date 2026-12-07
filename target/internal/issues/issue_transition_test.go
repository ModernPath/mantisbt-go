package issues

import (
	"errors"
	"testing"

	"mantisbtmodern.local/pilot/internal/projects"
)

type transitionTestWorkflow struct {
	order []int
	edges map[int][]int
}

func (workflow transitionTestWorkflow) Rank(status int) (int, bool) {
	for rank, code := range workflow.order {
		if code == status {
			return rank, true
		}
	}
	return 0, false
}

func (workflow transitionTestWorkflow) AllowsTransition(source, destination int) bool {
	targets, exists := workflow.edges[source]
	if !exists {
		return true
	}
	for _, target := range targets {
		if target == destination {
			return true
		}
	}
	return false
}

func testLifecyclePolicy() LifecyclePolicy {
	return LifecyclePolicy{
		Workflow:     transitionTestWorkflow{order: []int{10, 20, 30, 40, 50, 80, 90}},
		SubmitStatus: 10, ResolvedStatus: 80, ClosedStatus: 90, ReopenStatus: 20, ReadOnlyStatus: 80,
		StatusThreshold: projects.Developer, ReportThreshold: projects.Reporter,
		ReopenThreshold: projects.Developer, ReadOnlyOverride: projects.Manager,
		ResolutionOrder: []int{10, 20, 30, 40}, FixedResolution: 20, ReopenResolution: 30,
		AllowReporterReopen: true,
	}
}

func lifecycleStatus(code int) *int { return &code }

func TestIssueLifecycleClassifiesByCurrentSource(t *testing.T) {
	policy := testLifecyclePolicy()
	reporter := LifecycleState{Status: 80, Resolution: 20, ActorRole: projects.Reporter, ActorIsReporter: true}
	request := LifecycleRequest{Action: ReopenIssue, Status: lifecycleStatus(20)}
	result, err := DecideIssueTransition(policy, reporter, request, LifecycleChecks{})
	if err != nil || result.Status != 20 || result.Resolution != 30 || !result.Changed {
		t.Fatalf("eligible reporter reopen = %+v, %v", result, err)
	}
	request.Action = ChangeStatus
	if _, err := DecideIssueTransition(policy, reporter, request, LifecycleChecks{}); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("ordinary action on the same reopen edge = %v", err)
	}
	reporter.Status = 10
	if _, err := DecideIssueTransition(policy, reporter, request, LifecycleChecks{}); !errors.Is(err, ErrLifecycleForbidden) {
		t.Fatalf("ordinary active-to-Feedback must require ordinary policy: %v", err)
	}
	request.Action = ReopenIssue
	if _, err := DecideIssueTransition(policy, reporter, request, LifecycleChecks{}); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("reopen action on an ordinary edge = %v", err)
	}
}

func TestIssueLifecyclePreservesOmittedReopenedResolution(t *testing.T) {
	policy := testLifecyclePolicy()
	current := LifecycleState{Status: 80, Resolution: 20, ActorRole: projects.Developer}
	reopened, err := DecideIssueTransition(policy, current, LifecycleRequest{Action: ReopenIssue}, LifecycleChecks{})
	if err != nil {
		t.Fatalf("reopen for forward transition: %v", err)
	}
	current.Status, current.Resolution = reopened.Status, reopened.Resolution
	request := LifecycleRequest{Action: ChangeStatus, Status: lifecycleStatus(50)}
	result, err := DecideIssueTransition(policy, current, request, LifecycleChecks{})
	if err != nil || result.Status != 50 || result.Resolution != 30 || !result.Changed {
		t.Fatalf("ordinary change must preserve the omitted reopened resolution: %+v, %v", result, err)
	}
	request.Resolution = lifecycleStatus(30)
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("explicit forged Reopened resolution = %v", err)
	}
}

func TestIssueLifecycleRequiresVerifiedFieldsAndDependencies(t *testing.T) {
	policy := testLifecyclePolicy()
	current := LifecycleState{Status: 50, Resolution: 10, ActorRole: projects.Developer}
	request := LifecycleRequest{Action: ResolveIssue, Status: lifecycleStatus(80), Resolution: lifecycleStatus(20)}
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{Dependencies: LifecycleAllowed}); !errors.Is(err, ErrLifecycleFields) {
		t.Fatalf("unverified required fields = %v", err)
	}
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{RequiredFields: LifecycleAllowed}); !errors.Is(err, ErrLifecycleDependencies) {
		t.Fatalf("unverified dependency policy = %v", err)
	}
	checks := LifecycleChecks{RequiredFields: LifecycleAllowed, Dependencies: LifecycleDenied}
	if _, err := DecideIssueTransition(policy, current, request, checks); !errors.Is(err, ErrLifecycleDependencies) {
		t.Fatalf("blocked dependency without override = %v", err)
	}
	policy.AllowUnresolvedChildren = true
	result, err := DecideIssueTransition(policy, current, request, checks)
	if err != nil || !result.Changed || !result.DependencyOverride {
		t.Fatalf("explicit override on a verified blocked dependency = %+v, %v", result, err)
	}
	checks.Dependencies = LifecycleUnverified
	if _, err := DecideIssueTransition(policy, current, request, checks); !errors.Is(err, ErrLifecycleDependencies) {
		t.Fatalf("override must not bypass unavailable child policy: %v", err)
	}
}

// Epic 943 S7/S8 domain coverage for independent close authorization and resolution preservation.
func TestIssueLifecycleCloseReporterExceptionKeepsRequirements(t *testing.T) {
	policy := testLifecyclePolicy()
	policy.AllowReporterClose = true
	policy.TargetStatusThresholds = map[int]projects.Role{90: projects.Manager}
	request := LifecycleRequest{Action: CloseIssue}
	owner := LifecycleState{Status: 80, Resolution: 20, ActorRole: projects.Viewer, ActorIsReporter: true}
	checks := LifecycleChecks{RequiredFields: LifecycleAllowed, Dependencies: LifecycleAllowed}
	result, err := DecideIssueTransition(policy, owner, request, checks)
	if err != nil || result.Status != 90 || result.Resolution != 20 {
		t.Fatalf("eligible below-report-threshold owner close = %+v, %v", result, err)
	}
	if _, err := DecideIssueTransition(policy, owner, request, LifecycleChecks{Dependencies: LifecycleAllowed}); !errors.Is(err, ErrLifecycleFields) {
		t.Fatalf("owner close with unverified fields = %v", err)
	}
	owner.ActorIsReporter = false
	if _, err := DecideIssueTransition(policy, owner, request, checks); !errors.Is(err, ErrLifecycleForbidden) {
		t.Fatalf("nonowner below close threshold = %v", err)
	}
	owner.ActorRole = projects.Manager
	owner.Status = 90
	if _, err := DecideIssueTransition(policy, owner, request, checks); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("already closed issue = %v", err)
	}
	owner.Status = 10
	owner.Resolution = 10
	if _, err := DecideIssueTransition(policy, owner, request, checks); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("direct close needs a final resolution = %v", err)
	}
	request.Resolution = lifecycleStatus(20)
	if _, err := DecideIssueTransition(policy, owner, request, checks); err != nil {
		t.Fatalf("eligible manager's direct close with final resolution = %v", err)
	}
}

// Epic 943 S2/S9 domain coverage for scoped action rules and configured status ordering.
func TestIssueLifecycleUsesProjectWorkflowAndThresholds(t *testing.T) {
	policy := testLifecyclePolicy()
	policy.Workflow = transitionTestWorkflow{order: []int{10, 20, 87, 50, 80, 90}}
	policy.ReadOnlyStatus = 87
	policy.TargetStatusThresholds = map[int]projects.Role{87: projects.Manager}
	current := LifecycleState{Status: 10, Resolution: 10, ActorRole: projects.Developer}
	request := LifecycleRequest{Action: ChangeStatus, Status: lifecycleStatus(87)}
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); !errors.Is(err, ErrLifecycleForbidden) {
		t.Fatalf("configured per-status role = %v", err)
	}
	current.ActorRole = projects.Manager
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); err != nil {
		t.Fatalf("custom status ranks as active despite its numeric code: %v", err)
	}
	current.Status, current.ActorRole = 87, projects.Developer
	request.Status = lifecycleStatus(50)
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); !errors.Is(err, ErrLifecycleForbidden) {
		t.Fatalf("configured read-only active status = %v", err)
	}
	current.ActorRole = projects.Manager
	policy.Workflow = transitionTestWorkflow{order: []int{10, 20, 87, 50, 80, 90}, edges: map[int][]int{87: {}}}
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); !errors.Is(err, ErrLifecycleForbidden) {
		t.Fatalf("configured empty workflow row must deny: %v", err)
	}
	policy.Workflow = transitionTestWorkflow{order: []int{10, 20, 87, 50, 80, 90}, edges: map[int][]int{87: {50}}}
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); err != nil {
		t.Fatalf("configured edge plus read-only override = %v", err)
	}
	policy.Workflow = nil
	if _, err := DecideIssueTransition(policy, current, request, LifecycleChecks{}); !errors.Is(err, ErrLifecycleUnavailable) {
		t.Fatalf("unavailable policy = %v", err)
	}
}

// Epic 943 S4 domain coverage for explicit handler admission after action classification.
func TestIssueLifecycleRequiresSeparateHandlerEligibility(t *testing.T) {
	policy := testLifecyclePolicy()
	current := LifecycleState{Status: 50, Resolution: 10, ActorRole: projects.Developer}
	handler := "selected handler"
	request := LifecycleRequest{Action: ResolveIssue, Status: lifecycleStatus(80), Resolution: lifecycleStatus(20), Handler: &handler}
	checks := LifecycleChecks{RequiredFields: LifecycleAllowed, Dependencies: LifecycleAllowed}
	if _, err := DecideIssueTransition(policy, current, request, checks); !errors.Is(err, ErrLifecycleHandler) {
		t.Fatalf("resolve with unverified handler = %v", err)
	}
	checks.Handler = LifecycleAllowed
	if result, err := DecideIssueTransition(policy, current, request, checks); err != nil || result.Handler == nil || *result.Handler != handler {
		t.Fatalf("resolve with explicitly eligible handler = %+v, %v", result, err)
	}
	request.Handler = nil
	if result, err := DecideIssueTransition(policy, current, request, checks); err != nil || result.Handler != nil {
		t.Fatalf("resolve with omitted handler = %+v, %v", result, err)
	}
	current.Status = 80
	if _, err := DecideIssueTransition(policy, current, request, checks); !errors.Is(err, ErrInvalidLifecycleAction) {
		t.Fatalf("resolve may not repeat within the resolved band: %v", err)
	}
}
