package triage

import (
	"context"
	"errors"
	"time"

	"mantisbtmodern.local/pilot/internal/id"
)

var errLeaseLost = errors.New("triage worker lease lost")

type RunAccess interface {
	Catalogue
	Source(context.Context, string, string) (IssueRef, error)
}

type Runs struct {
	access        RunAccess
	reviewer      *Reviewer
	store         RunStore
	decisions     Decisions
	accountActive func(string) bool
}

func NewRuns(access RunAccess, reviewer *Reviewer, store RunStore, accountActive func(string) bool) *Runs {
	return &Runs{access: access, reviewer: reviewer, store: store, accountActive: accountActive}
}

func (s *Runs) CanRequest(ctx context.Context, actor, issueID string) (bool, error) {
	source, err := s.source(ctx, actor, issueID)
	if errors.Is(err, ErrUnavailable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	version, err := s.store.PolicyVersion(ctx, source.ProjectID)
	return version > 0, err
}

func (s *Runs) Request(ctx context.Context, actor, issueID, key string) (RunView, error) {
	if !id.IsCanonical(key) {
		return RunView{}, ErrInvalidRequest
	}
	source, err := s.source(ctx, actor, issueID)
	if err != nil {
		return RunView{}, err
	}
	run, err := s.store.Create(ctx, actor, key, source)
	if err != nil {
		return RunView{}, err
	}
	// The receipt points to the current view without disclosing any stored result.
	return RunView{ID: run.ID, Status: RunPending, SourceIssue: source.ID, SourceProject: source.ProjectID}, nil
}

func (s *Runs) Get(ctx context.Context, actor, runID string) (RunView, error) {
	if !s.accountActive(actor) || !id.IsCanonical(runID) {
		return RunView{}, ErrUnavailable
	}
	run, err := s.store.Find(ctx, actor, runID)
	if err != nil {
		return RunView{}, err
	}
	var decision DecisionState
	decisionStale := false
	if s.decisions != nil && (run.Status == RunProposal || run.Status == RunStale) {
		decision, err = s.decisions.State(ctx, actor, runID)
		decisionStale = errors.Is(err, ErrStale)
		if err != nil && !decisionStale {
			return RunView{}, err
		}
		if decision.Choice != "" {
			return decidedView(decision)
		}
	}
	source, err := s.source(ctx, actor, run.Source.ID)
	if err != nil {
		return RunView{}, err
	}
	view := RunView{ID: run.ID, Status: RunStale, SourceIssue: source.ID, SourceProject: source.ProjectID}
	if decisionStale || source != run.Source || run.Status == RunStale || !time.Now().Before(run.ExpiresAt) {
		return view, nil
	}
	if run.Status == RunProposal {
		if run.Original == nil {
			return view, nil
		}
		outcome := Outcome{Source: run.Source, Original: run.Original, Reason: run.Reason}
		err = s.reviewer.CheckOutcome(ctx, actor, outcome)
		if errors.Is(err, ErrStale) {
			return view, nil
		}
		if err != nil {
			return RunView{}, err
		}
	}
	version, err := s.store.PolicyVersion(ctx, source.ProjectID)
	if err != nil {
		return RunView{}, err
	}
	if version == 0 || version != run.PolicyVersion {
		return view, nil
	}
	view.Status = run.Status
	if run.Status == RunWorking {
		view.Status = RunPending
	}
	if run.Status == RunProposal {
		view.OriginalIssue, view.OriginalProject, view.Reason = run.Original.ID, run.Original.ProjectID, run.Reason
		view.ActionID = decision.ActionID
	}
	return view, nil
}

func (s *Runs) source(ctx context.Context, actor, issueID string) (IssueRef, error) {
	if !s.accountActive(actor) || !id.IsCanonical(issueID) {
		return IssueRef{}, ErrUnavailable
	}
	return s.access.Source(ctx, actor, issueID)
}

// Work processes at most one claim. Store finalization conditionally accepts only the current lease.
func (s *Runs) Work(ctx context.Context) (bool, error) {
	run, claimed, err := s.store.Claim(ctx)
	if err != nil || !claimed {
		return claimed, err
	}
	checkLease := func(ctx context.Context) error {
		if !time.Now().Before(run.LeaseUntil) {
			return errLeaseLost
		}
		version, err := s.store.PolicyVersion(ctx, run.Source.ProjectID)
		if err != nil {
			return err
		}
		if version == 0 || version != run.PolicyVersion {
			return errLeaseLost
		}
		if !s.accountActive(run.Actor) {
			return ErrStale
		}
		if !time.Now().Before(run.LeaseUntil) {
			return errLeaseLost
		}
		return nil
	}
	err = checkLease(ctx)
	var outcome Outcome
	if err == nil {
		leaseContext, cancel := context.WithDeadline(ctx, run.LeaseUntil)
		outcome, err = s.reviewer.review(leaseContext, run.Actor, run.Source.ID, &run.Source, checkLease)
		if leaseContext.Err() != nil {
			err = errLeaseLost
		}
		cancel()
	}
	status := RunNoMatch
	switch {
	case errors.Is(err, errLeaseLost):
		return true, nil
	case errors.Is(err, ErrStale), errors.Is(err, ErrUnavailable):
		status = RunStale
	case errors.Is(err, ErrProvider):
		status = RunFailed
	case err != nil:
		return true, err
	case outcome.Original != nil:
		status = RunProposal
	}
	if !s.accountActive(run.Actor) {
		status, outcome = RunStale, Outcome{}
	}
	_, err = s.store.Finish(ctx, run, status, outcome)
	return true, err
}
