package projects

import (
	"context"
	"errors"
	"math"
	"regexp"
	"slices"
)

var ErrInvalidIssueWritePolicy = errors.New("invalid project issue write policy")

// IssueStatus carries the exact stored status and its legacy numeric identity.
type IssueStatus struct {
	Key  string `json:"key"`
	Code int    `json:"code"`
}

type IssueResolution struct {
	Key  string
	Code int
}

// IssueWritePolicies is called with the owning project's guarded write transaction.
type IssueWritePolicies interface {
	IssueWritePolicy(ctx context.Context, tx Query, projectID string) (IssueWritePolicy, error)
}

// IssueWritePolicy is the Projects-owned effective policy for the owning project.
// A missing Workflow row uses legacy fallback; a present empty row forbids all transitions.
type IssueWritePolicy struct {
	UpdateThreshold  Role
	AssignThreshold  Role
	HandleThreshold  Role
	ReadOnlyOverride Role
	ReadOnlyStatus   int
	AssignedStatus   int
	AutoAssign       bool
	Statuses         []IssueStatus
	Priorities       []int
	Workflow         map[int][]int
	Lifecycle        IssueLifecyclePolicy
}

// IssueLifecyclePolicy shares status identity and ordering with ordinary issue edits.
type IssueLifecyclePolicy struct {
	SubmitStatus            int            `json:"submit_status"`
	ResolvedStatus          int            `json:"resolved_status"`
	ClosedStatus            int            `json:"closed_status"`
	ReopenStatus            int            `json:"reopen_status"`
	FixedResolution         int            `json:"fixed_resolution"`
	ReopenResolution        int            `json:"reopen_resolution"`
	StatusThreshold         Role           `json:"status_threshold"`
	ReportThreshold         Role           `json:"report_threshold"`
	ReopenThreshold         Role           `json:"reopen_threshold"`
	TargetStatusThresholds  map[int]Role   `json:"target_status_thresholds"`
	ResolutionOrder         []int          `json:"resolution_order"`
	ResolutionKeys          map[int]string `json:"resolution_keys"`
	AllowReporterClose      bool           `json:"allow_reporter_close"`
	AllowReporterReopen     bool           `json:"allow_reporter_reopen"`
	AllowUnresolvedChildren bool           `json:"allow_unresolved_children"`
}

// DefaultIssueWritePolicy preserves the unconfigured legacy project defaults.
func DefaultIssueWritePolicy() IssueWritePolicy {
	return IssueWritePolicy{
		UpdateThreshold: Updater, AssignThreshold: Developer, HandleThreshold: Developer,
		ReadOnlyOverride: Manager, ReadOnlyStatus: 80, AssignedStatus: 50, AutoAssign: true,
		Statuses: []IssueStatus{
			{Key: "new", Code: 10}, {Key: "feedback", Code: 20},
			{Key: "acknowledged", Code: 30}, {Key: "confirmed", Code: 40},
			{Key: "in-progress", Code: 50}, {Key: "resolved", Code: 80}, {Key: "closed", Code: 90},
		},
		Priorities: []int{10, 20, 30, 40, 50, 60},
		Lifecycle: IssueLifecyclePolicy{
			SubmitStatus: 10, ResolvedStatus: 80, ClosedStatus: 90, ReopenStatus: 20,
			FixedResolution: 20, ReopenResolution: 30, StatusThreshold: Developer,
			ReportThreshold: Reporter, ReopenThreshold: Developer, AllowReporterReopen: true,
			ResolutionOrder: []int{10, 20, 30, 40, 50, 60, 70, 80, 90},
			ResolutionKeys: map[int]string{
				10: "open", 20: "fixed", 30: "reopened", 40: "unable-to-reproduce", 50: "not-fixable",
				60: "duplicate", 70: "no-change-required", 80: "suspended", 90: "wont-fix",
			},
		},
	}
}

func (policy IssueWritePolicy) Rank(code int) (int, bool) {
	rank := slices.IndexFunc(policy.Statuses, func(status IssueStatus) bool { return status.Code == code })
	return rank, rank >= 0
}

func (policy IssueWritePolicy) Status(code int) (IssueStatus, bool) {
	rank, found := policy.Rank(code)
	if !found {
		return IssueStatus{}, false
	}
	return policy.Statuses[rank], true
}

// CurrentStatus treats an imported numeric identity as authoritative.
func (policy IssueWritePolicy) CurrentStatus(key string, legacyCode *int) (IssueStatus, bool) {
	if legacyCode != nil {
		return policy.Status(*legacyCode)
	}
	for _, status := range policy.Statuses {
		if status.Key == key {
			return status, true
		}
	}
	return IssueStatus{}, false
}

func (policy IssueWritePolicy) Precedes(source, destination int) bool {
	sourceRank, sourceKnown := policy.Rank(source)
	destinationRank, destinationKnown := policy.Rank(destination)
	return sourceKnown && destinationKnown && sourceRank < destinationRank
}

func (policy IssueWritePolicy) AllowsTransition(source, destination int) bool {
	if _, ok := policy.Rank(source); !ok {
		return false
	}
	if _, ok := policy.Rank(destination); !ok {
		return false
	}
	allowed, restricted := policy.Workflow[source]
	return !restricted || slices.Contains(allowed, destination)
}

func (policy IssueWritePolicy) AllowsPriority(priority int) bool {
	return slices.Contains(policy.Priorities, priority)
}

func (policy IssueLifecyclePolicy) Resolution(code int) (IssueResolution, bool) {
	key, found := policy.ResolutionKeys[code]
	if !found {
		return IssueResolution{}, false
	}
	return IssueResolution{Key: key, Code: code}, true
}

func (policy IssueLifecyclePolicy) CurrentResolution(key string, legacyCode *int) (IssueResolution, bool) {
	if legacyCode != nil {
		return policy.Resolution(*legacyCode)
	}
	for _, code := range policy.ResolutionOrder {
		if policy.ResolutionKeys[code] == key {
			return IssueResolution{Key: key, Code: code}, true
		}
	}
	return IssueResolution{}, false
}

var canonicalIssuePolicyKey = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$`)

// Validate rejects inconsistent effective policies before a protected write.
// An unmapped Assigned status suppresses automatic assignment while ordinary edits remain available.
func (policy IssueWritePolicy) Validate() error {
	if !policy.UpdateThreshold.Valid() || !policy.AssignThreshold.Valid() || !policy.HandleThreshold.Valid() ||
		!policy.ReadOnlyOverride.Valid() || !validIssuePolicyCode(policy.AssignedStatus) || !validIssuePolicyCodes(policy.Priorities) {
		return ErrInvalidIssueWritePolicy
	}
	defaultPolicy := DefaultIssueWritePolicy()
	codes, keys := make(map[int]bool), make(map[string]bool)
	for _, status := range policy.Statuses {
		if !validIssuePolicyCode(status.Code) || !canonicalIssuePolicyKey.MatchString(status.Key) || codes[status.Code] || keys[status.Key] {
			return ErrInvalidIssueWritePolicy
		}
		if known, exists := defaultPolicy.Status(status.Code); exists && known.Key != status.Key {
			return ErrInvalidIssueWritePolicy
		}
		if known, exists := defaultPolicy.CurrentStatus(status.Key, nil); exists && known.Code != status.Code {
			return ErrInvalidIssueWritePolicy
		}
		codes[status.Code], keys[status.Key] = true, true
	}
	if !codes[policy.ReadOnlyStatus] || !policy.validLifecycle(codes, defaultPolicy.Lifecycle) {
		return ErrInvalidIssueWritePolicy
	}
	for source, destinations := range policy.Workflow {
		if !codes[source] || destinations == nil {
			return ErrInvalidIssueWritePolicy
		}
		seen := make(map[int]bool)
		for _, code := range destinations {
			if !codes[code] || seen[code] {
				return ErrInvalidIssueWritePolicy
			}
			seen[code] = true
		}
	}
	return nil
}

func validIssuePolicyCode(code int) bool {
	return code > 0 && code <= math.MaxInt32
}

func validIssuePolicyCodes(values []int) bool {
	if len(values) == 0 {
		return false
	}
	seen := make(map[int]bool)
	for _, value := range values {
		if !validIssuePolicyCode(value) || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

func (policy IssueWritePolicy) validLifecycle(statusCodes map[int]bool, defaults IssueLifecyclePolicy) bool {
	lifecycle := policy.Lifecycle
	if !lifecycle.StatusThreshold.Valid() || !lifecycle.ReportThreshold.Valid() || !lifecycle.ReopenThreshold.Valid() ||
		!policy.Precedes(lifecycle.SubmitStatus, lifecycle.ResolvedStatus) || !policy.Precedes(lifecycle.ReopenStatus, lifecycle.ResolvedStatus) ||
		!policy.Precedes(lifecycle.ResolvedStatus, lifecycle.ClosedStatus) || !validIssuePolicyCodes(lifecycle.ResolutionOrder) ||
		len(lifecycle.ResolutionKeys) != len(lifecycle.ResolutionOrder) {
		return false
	}
	if _, found := lifecycle.Resolution(lifecycle.FixedResolution); !found || lifecycle.FixedResolution == lifecycle.ReopenResolution {
		return false
	}
	if _, found := lifecycle.Resolution(lifecycle.ReopenResolution); !found {
		return false
	}
	for code, threshold := range lifecycle.TargetStatusThresholds {
		if !statusCodes[code] || !threshold.Valid() {
			return false
		}
	}
	seen := make(map[string]bool)
	for _, code := range lifecycle.ResolutionOrder {
		key := lifecycle.ResolutionKeys[code]
		if !canonicalIssuePolicyKey.MatchString(key) || seen[key] {
			return false
		}
		if known, exists := defaults.Resolution(code); exists && known.Key != key {
			return false
		}
		if known, exists := defaults.CurrentResolution(key, nil); exists && known.Code != code {
			return false
		}
		seen[key] = true
	}
	return true
}
