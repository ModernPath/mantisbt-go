package issues

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/projects"
)

var (
	ErrInvalidLifecycleAction = errors.New("invalid lifecycle action")
	ErrLifecycleForbidden     = errors.New("lifecycle action forbidden")
	ErrLifecycleUnavailable   = errors.New("lifecycle policy unavailable")
	ErrLifecycleFields        = errors.New("required lifecycle fields unavailable or invalid")
	ErrLifecycleDependencies  = errors.New("lifecycle action blocked by dependencies")
	ErrIssueLifecycleStale    = errors.New("stale issue lifecycle revision")
	ErrLifecycleHandler       = errors.New("lifecycle handler unavailable or ineligible")
)

type LifecycleAction string

const (
	ChangeStatus LifecycleAction = "change_status"
	ResolveIssue LifecycleAction = "resolve"
	CloseIssue   LifecycleAction = "close"
	ReopenIssue  LifecycleAction = "reopen"
)

type IssueLifecycleDraft struct {
	IssueID  string
	Revision int64
	Request  LifecycleRequest
}

type IssueLifecycleWriteResult struct {
	ProjectID  string
	Revision   int64
	Transition LifecycleResult
}

type IssueLifecycleWriter interface {
	ChangeIssueLifecycle(context.Context, string, IssueLifecycleDraft) (IssueLifecycleWriteResult, error)
}

type LifecycleWorkflow interface {
	Rank(status int) (int, bool)
	AllowsTransition(source, destination int) bool
}

type LifecyclePolicy struct {
	Workflow                                                                 LifecycleWorkflow
	SubmitStatus, ResolvedStatus, ClosedStatus, ReopenStatus, ReadOnlyStatus int
	StatusThreshold, ReportThreshold, ReopenThreshold, ReadOnlyOverride      projects.Role
	TargetStatusThresholds                                                   map[int]projects.Role
	ResolutionOrder                                                          []int
	FixedResolution, ReopenResolution                                        int
	AllowReporterClose, AllowReporterReopen, AllowUnresolvedChildren         bool
}

type LifecycleState struct {
	Status, Resolution int
	ActorRole          projects.Role
	ActorIsReporter    bool
}

type LifecycleRequest struct {
	Action             LifecycleAction
	Status, Resolution *int
	Handler            *string
	Fields             map[string]string
}

// ValidResolveHandler checks the explicit opaque actor identifier. An omitted
// handler keeps the issue's assignee, and Resolve never clears a handler.
func ValidResolveHandler(handler string) bool {
	return handler != "" && len(handler) <= 255 && utf8.ValidString(handler) &&
		strings.TrimSpace(handler) == handler && !strings.ContainsRune(handler, 0)
}

type LifecycleDecision uint8

const (
	LifecycleUnverified LifecycleDecision = iota
	LifecycleAllowed
	LifecycleDenied
)

type LifecycleChecks struct {
	RequiredFields, Dependencies, Handler LifecycleDecision
}

type LifecycleResult struct {
	Action                      LifecycleAction
	Status, Resolution          int
	Handler                     *string
	Changed, DependencyOverride bool
}

// DecideIssueTransition implements Epic 943's action policy for a currently visible issue.
// The caller loads state, authorization and checks from the same guarded transaction.
// The same decision can be used to project choices from an authorized read snapshot.
func DecideIssueTransition(policy LifecyclePolicy, current LifecycleState, request LifecycleRequest, checks LifecycleChecks) (LifecycleResult, error) {
	destination, err := lifecycleDestination(policy, request)
	if err != nil {
		return LifecycleResult{}, err
	}
	ranks, err := lifecycleRanks(policy, current, destination)
	if err != nil {
		return LifecycleResult{}, err
	}
	action := classifyLifecycleTransition(ranks, destination, policy)
	if action == "" || action != request.Action || (request.Handler != nil && (action != ResolveIssue || !ValidResolveHandler(*request.Handler))) {
		return LifecycleResult{}, ErrInvalidLifecycleAction
	}
	if !policy.permitsLifecycleAction(current, action, destination, ranks) ||
		(destination != current.Status && !policy.Workflow.AllowsTransition(current.Status, destination)) {
		return LifecycleResult{}, ErrLifecycleForbidden
	}
	resolution, err := lifecycleResolution(policy, current, action, request.Resolution)
	if err != nil {
		return LifecycleResult{}, err
	}
	if request.Handler != nil && checks.Handler != LifecycleAllowed {
		return LifecycleResult{}, ErrLifecycleHandler
	}
	result := LifecycleResult{Action: action, Status: destination, Resolution: resolution, Handler: request.Handler}
	if action == ResolveIssue || action == CloseIssue {
		if checks.RequiredFields != LifecycleAllowed {
			return LifecycleResult{}, ErrLifecycleFields
		}
		switch {
		case checks.Dependencies == LifecycleAllowed:
		case checks.Dependencies == LifecycleDenied && policy.AllowUnresolvedChildren:
			result.DependencyOverride = true
		default:
			return LifecycleResult{}, ErrLifecycleDependencies
		}
	}
	result.Changed = destination != current.Status
	if !result.Changed && resolution != current.Resolution {
		return LifecycleResult{}, ErrInvalidLifecycleAction
	}
	return result, nil
}

func lifecycleDestination(policy LifecyclePolicy, request LifecycleRequest) (int, error) {
	if request.Status != nil {
		return *request.Status, nil
	}
	switch request.Action {
	case CloseIssue:
		return policy.ClosedStatus, nil
	case ReopenIssue:
		return policy.ReopenStatus, nil
	default:
		return 0, ErrInvalidLifecycleAction
	}
}

type lifecycleStatusRanks struct {
	source, destination, resolved, closed, readOnly int
}

func lifecycleRanks(policy LifecyclePolicy, current LifecycleState, destination int) (lifecycleStatusRanks, error) {
	if policy.Workflow == nil || !policy.StatusThreshold.Valid() || !policy.ReportThreshold.Valid() ||
		!policy.ReopenThreshold.Valid() || !policy.ReadOnlyOverride.Valid() ||
		(current.ActorRole != 0 && !current.ActorRole.Valid()) {
		return lifecycleStatusRanks{}, ErrLifecycleUnavailable
	}
	source, sourceKnown := policy.Workflow.Rank(current.Status)
	resolved, resolvedKnown := policy.Workflow.Rank(policy.ResolvedStatus)
	closed, closedKnown := policy.Workflow.Rank(policy.ClosedStatus)
	readOnly, readOnlyKnown := policy.Workflow.Rank(policy.ReadOnlyStatus)
	submit, submitKnown := policy.Workflow.Rank(policy.SubmitStatus)
	reopen, reopenKnown := policy.Workflow.Rank(policy.ReopenStatus)
	if !sourceKnown || !resolvedKnown || !closedKnown || !readOnlyKnown || !submitKnown || !reopenKnown ||
		resolved >= closed || submit >= resolved || reopen >= resolved || policy.FixedResolution == policy.ReopenResolution ||
		!slices.Contains(policy.ResolutionOrder, policy.FixedResolution) || !slices.Contains(policy.ResolutionOrder, policy.ReopenResolution) {
		return lifecycleStatusRanks{}, ErrLifecycleUnavailable
	}
	target, targetKnown := policy.Workflow.Rank(destination)
	if !targetKnown {
		return lifecycleStatusRanks{}, ErrInvalidLifecycleAction
	}
	if role, present := policy.TargetStatusThresholds[destination]; present && !role.Valid() {
		return lifecycleStatusRanks{}, ErrLifecycleUnavailable
	}
	return lifecycleStatusRanks{source: source, destination: target, resolved: resolved, closed: closed, readOnly: readOnly}, nil
}

func classifyLifecycleTransition(ranks lifecycleStatusRanks, destination int, policy LifecyclePolicy) LifecycleAction {
	switch {
	case ranks.source < ranks.resolved && ranks.destination < ranks.resolved:
		return ChangeStatus
	case ranks.source < ranks.resolved && ranks.destination >= ranks.resolved && ranks.destination < ranks.closed:
		return ResolveIssue
	case ranks.source < ranks.closed && destination == policy.ClosedStatus:
		return CloseIssue
	case ranks.source >= ranks.resolved && destination == policy.ReopenStatus:
		return ReopenIssue
	default:
		return ""
	}
}

func (policy LifecyclePolicy) permitsLifecycleAction(current LifecycleState, action LifecycleAction, destination int, ranks lifecycleStatusRanks) bool {
	if action == CloseIssue && ranks.source >= ranks.resolved && current.ActorIsReporter && policy.AllowReporterClose {
		return true
	}
	if action == ReopenIssue && current.ActorIsReporter && policy.AllowReporterReopen && current.ActorRole >= policy.ReportThreshold {
		return true
	}
	targetThreshold, configured := policy.TargetStatusThresholds[destination]
	if !configured {
		targetThreshold = policy.StatusThreshold
		if destination == policy.SubmitStatus {
			targetThreshold = policy.ReportThreshold
		}
	}
	if current.ActorRole < policy.StatusThreshold || current.ActorRole < targetThreshold {
		return false
	}
	if action == ReopenIssue {
		return current.ActorRole >= policy.ReopenThreshold
	}
	return action == CloseIssue || ranks.source < ranks.readOnly || current.ActorRole >= policy.ReadOnlyOverride
}

func lifecycleResolution(policy LifecyclePolicy, current LifecycleState, action LifecycleAction, requested *int) (int, error) {
	if action == ReopenIssue {
		if requested != nil && *requested != policy.ReopenResolution {
			return 0, ErrInvalidLifecycleAction
		}
		return policy.ReopenResolution, nil
	}
	if action == ChangeStatus && requested == nil {
		return current.Resolution, nil
	}
	if action == ResolveIssue && requested == nil {
		return 0, ErrInvalidLifecycleAction
	}
	resolution := current.Resolution
	if requested != nil {
		resolution = *requested
	}
	index := slices.Index(policy.ResolutionOrder, resolution)
	if index < 0 || resolution == policy.ReopenResolution {
		return 0, ErrInvalidLifecycleAction
	}
	fixed := slices.Index(policy.ResolutionOrder, policy.FixedResolution)
	if (action == ChangeStatus && index >= fixed) || (action != ChangeStatus && index < fixed) {
		return 0, ErrInvalidLifecycleAction
	}
	return resolution, nil
}

// LifecycleOption is an available action derived from the current Inspector snapshot.
type LifecycleOption struct {
	Action     LifecycleAction
	Status     int
	Resolution int
	Label      string
}

type IssueLifecycleControls struct {
	Revision int64
	Options  []LifecycleOption
}
