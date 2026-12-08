package issues

import (
	"context"
	"errors"
)

var (
	// ErrWorkflowInvalid indicates an invalid transition graph or role threshold.
	ErrWorkflowInvalid = errors.New("invalid workflow policy")
)

// WorkflowPolicy defines allowed status transitions and role thresholds.
// UR-310-0 / SR-372-0 / UR-311-0 / SR-373-0
type WorkflowPolicy struct {
	Transitions      map[string][]string
	UpdateThreshold  int16
	ResolveThreshold int16
	CloseThreshold   int16
}

// EffectiveWorkflow includes resolved policy and explicit-vs-inherited provenance.
// SR-373-0
type EffectiveWorkflow struct {
	Policy     WorkflowPolicy
	Provenance string // "default", "site", "project"
}

// DefaultWorkflowPolicy returns the compiled default MantisBT workflow policy.
func DefaultWorkflowPolicy() WorkflowPolicy {
	return WorkflowPolicy{
		Transitions: map[string][]string{
			"new":         {"in-progress", "resolved", "closed"},
			"in-progress": {"resolved", "closed"},
			"resolved":    {"in-progress", "closed"},
			"closed":      {"in-progress"},
		},
		UpdateThreshold:  40,
		ResolveThreshold: 55,
		CloseThreshold:   70,
	}
}

func ValidRoleThreshold(level int16) bool {
	switch level {
	case 10, 25, 40, 55, 70:
		return true
	default:
		return false
	}
}

func ValidWorkflowStatus(status string) bool {
	switch status {
	case "new", "in-progress", "resolved", "closed":
		return true
	default:
		return false
	}
}

// ValidateWorkflowPolicy checks that all transitions and thresholds are allowlisted.
func ValidateWorkflowPolicy(p WorkflowPolicy) error {
	if !ValidRoleThreshold(p.UpdateThreshold) || !ValidRoleThreshold(p.ResolveThreshold) || !ValidRoleThreshold(p.CloseThreshold) {
		return ErrWorkflowInvalid
	}
	if len(p.Transitions) == 0 {
		return ErrWorkflowInvalid
	}
	for from, tos := range p.Transitions {
		if !ValidWorkflowStatus(from) || len(tos) == 0 {
			return ErrWorkflowInvalid
		}
		for _, to := range tos {
			if !ValidWorkflowStatus(to) || to == from {
				return ErrWorkflowInvalid
			}
		}
	}
	return nil
}

// WorkflowService is the canonical Issues workflow policy evaluator and mutator.
// SR-372-0 / SR-373-0
type WorkflowService interface {
	ReadEffective(ctx context.Context, projectID string) (EffectiveWorkflow, error)
	UpdatePolicy(ctx context.Context, projectID string, policy WorkflowPolicy) error
	RestoreDefault(ctx context.Context, projectID string) error
}
