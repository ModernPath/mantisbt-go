package triage

import (
	"context"
	"errors"
)

var ErrDecisionConflict = errors.New("triage decision conflicts with current state")

type DecisionChoice string

const (
	ApproveDuplicate DecisionChoice = "apply"
	DismissProposal  DecisionChoice = "dismiss"
	RunApplied       RunStatus      = "applied"
	RunDismissed     RunStatus      = "dismissed"
)

type DecisionDraft struct {
	RunID, ActionID string
	Choice          DecisionChoice
}

type DecisionState struct {
	RunID, ActionID                       string
	SourceIssue, OriginalIssue, ProjectID string
	Choice                                DecisionChoice
	RelationshipID                        string
}

// Decisions serializes each explicit maintainer choice and its Issue effects.
// State yields the stable action ID, and validates current read access to any completed decision.
type Decisions interface {
	State(context.Context, string, string) (DecisionState, error)
	Decide(context.Context, string, DecisionDraft) (DecisionState, error)
}
