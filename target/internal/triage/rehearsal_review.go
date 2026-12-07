package triage

import (
	"context"
	"crypto/rand"
	"time"
)

const providerDeadline = 2 * time.Second

type Reviewer struct {
	catalogue Catalogue
	provider  Provider
}

func NewReviewer(catalogue Catalogue, provider Provider) *Reviewer {
	return &Reviewer{catalogue: catalogue, provider: provider}
}

// Review requests a typed opinion. It has no issue write dependency.
func (r *Reviewer) Review(ctx context.Context, actor, issueID string) (Outcome, error) {
	return r.review(ctx, actor, issueID, nil, nil)
}

func (r *Reviewer) review(ctx context.Context, actor, issueID string, expected *IssueRef, beforeDispatch func(context.Context) error) (Outcome, error) {
	if actor == "" || issueID == "" {
		return Outcome{}, ErrUnavailable
	}
	snapshot, err := r.catalogue.Read(ctx, actor, issueID)
	if err != nil {
		return Outcome{}, err
	}
	source := snapshot.Source.Ref
	if expected != nil && source != *expected {
		return Outcome{}, ErrStale
	}
	if source.ID != issueID || source.ProjectID == "" || source.Revision == "" || len(snapshot.Candidates) > MaxCandidates {
		return Outcome{}, ErrUnavailable
	}
	request := ProviderRequest{Source: makeProviderEvidence("", snapshot.Source), Candidates: make([]ProviderEvidence, 0, len(snapshot.Candidates))}
	refs := make([]IssueRef, 0, len(snapshot.Candidates))
	byToken := make(map[string]IssueRef, len(snapshot.Candidates))
	seen := map[string]bool{source.ID: true}
	for _, candidate := range snapshot.Candidates {
		ref := candidate.Ref
		if ref.ID == "" || seen[ref.ID] || ref.ProjectID != source.ProjectID || ref.Revision == "" {
			return Outcome{}, ErrUnavailable
		}
		token := rand.Text()
		byToken[token] = ref
		seen[ref.ID] = true
		refs = append(refs, ref)
		request.Candidates = append(request.Candidates, makeProviderEvidence(token, candidate))
	}
	if err := r.checkCurrent(ctx, actor, source, refs); err != nil {
		return Outcome{}, err
	}
	if len(refs) == 0 {
		return Outcome{Source: source}, nil
	}
	if beforeDispatch != nil {
		if err := beforeDispatch(ctx); err != nil {
			return Outcome{}, err
		}
	}
	providerCtx, cancel := context.WithTimeout(ctx, providerDeadline)
	body, err := r.provider.Review(providerCtx, request)
	providerErr := providerCtx.Err()
	cancel()
	if err != nil || providerErr != nil {
		return Outcome{}, ErrProvider
	}
	kind, token, reason, err := parseProviderOutcome(body)
	if err != nil {
		return Outcome{}, err
	}
	outcome := Outcome{Source: source}
	if kind == providerDuplicate {
		ref, ok := byToken[token]
		if !ok {
			return Outcome{}, ErrProvider
		}
		outcome.Original, outcome.Reason = &ref, reason
		refs = []IssueRef{ref}
	}
	if err := r.checkCurrent(ctx, actor, source, refs); err != nil {
		return Outcome{}, err
	}
	return outcome, nil
}

// CheckOutcome revalidates the evidence before an adapter makes a stored result visible.
func (r *Reviewer) CheckOutcome(ctx context.Context, actor string, outcome Outcome) error {
	refs := []IssueRef(nil)
	if outcome.Original != nil {
		refs = []IssueRef{*outcome.Original}
	}
	return r.checkCurrent(ctx, actor, outcome.Source, refs)
}

func (r *Reviewer) checkCurrent(ctx context.Context, actor string, source IssueRef, refs []IssueRef) error {
	current, err := r.catalogue.Current(ctx, actor, source, refs)
	if err != nil {
		return err
	}
	if !current {
		return ErrStale
	}
	return nil
}
