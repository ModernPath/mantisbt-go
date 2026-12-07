package triage

import (
	"context"
	"errors"
	"time"
)

var (
	ErrInvalidRequest = errors.New("invalid triage review request")
	ErrReviewLimit    = errors.New("too many pending triage reviews")
)

type RunStatus string

const (
	RunPending  RunStatus = "pending"
	RunWorking  RunStatus = "working"
	RunProposal RunStatus = "proposal"
	RunNoMatch  RunStatus = "no_match"
	RunFailed   RunStatus = "failed"
	RunStale    RunStatus = "stale"
)

// Run holds restricted state. Browser code uses RunView rather than this record.
type Run struct {
	ID, Actor     string
	Source        IssueRef
	Status        RunStatus
	Original      *IssueRef
	Reason        string
	PolicyVersion int64
	Generation    int64
	ExpiresAt     time.Time
	LeaseUntil    time.Time
}

type RunView struct {
	ActionID        string    `json:"action_id,omitempty"`
	RelationshipID  string    `json:"relationship_id,omitempty"`
	ID              string    `json:"id"`
	Status          RunStatus `json:"status"`
	SourceIssue     string    `json:"source_issue,omitempty"`
	OriginalIssue   string    `json:"original_issue,omitempty"`
	OriginalProject string    `json:"-"`
	SourceProject   string    `json:"-"`
	Reason          string    `json:"reason,omitempty"`
}

// RunStore governs durable requests, a project-level switch and worker leases.
// A zero PolicyVersion means the project has no enabled review policy.
type RunStore interface {
	PolicyVersion(context.Context, string) (int64, error)
	Create(context.Context, string, string, IssueRef) (Run, error)
	Find(context.Context, string, string) (Run, error)
	Claim(context.Context) (Run, bool, error)
	Finish(context.Context, Run, RunStatus, Outcome) (bool, error)
}
