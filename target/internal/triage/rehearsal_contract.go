package triage

import (
	"context"
	"errors"
)

var (
	ErrUnavailable = errors.New("triage review unavailable")
	ErrStale       = errors.New("triage evidence changed")
	ErrProvider    = errors.New("triage provider failed")
)

const MaxCandidates = 5

type IssueRef struct {
	ID, ProjectID, Revision string
}

type Evidence struct {
	Ref                  IssueRef
	Summary, Description string
}

type Snapshot struct {
	Source     Evidence
	Candidates []Evidence
}

// Catalogue provides authorization and freshness using current issue and project policy.
type Catalogue interface {
	Read(context.Context, string, string) (Snapshot, error)
	Current(context.Context, string, IssueRef, []IssueRef) (bool, error)
}

type ProviderEvidence struct {
	Token       string `json:"token,omitempty"`
	Summary     string `json:"summary"`
	Description string `json:"description"`
}

type ProviderRequest struct {
	Source     ProviderEvidence   `json:"source"`
	Candidates []ProviderEvidence `json:"candidates"`
}

// Provider returns JSON checked against the proposal schema before any evidence is published.
type Provider interface {
	Review(context.Context, ProviderRequest) ([]byte, error)
}

type Outcome struct {
	Source   IssueRef
	Original *IssueRef
	Reason   string
}
