package triage

import (
	"context"
	"errors"
	"testing"
	"time"
)

const (
	runTestID    = "90000000-0000-4000-8000-000000000001"
	runTestKey   = "90000000-0000-4000-8000-000000000002"
	runTestIssue = "90000000-0000-4000-8000-000000000003"
)

type runTestAccess struct {
	*testCatalogue
	sourceUnavailable bool
}

func (a runTestAccess) Source(_ context.Context, actor, issueID string) (IssueRef, error) {
	if a.sourceUnavailable || actor != "owner" || issueID != a.snapshot.Source.Ref.ID {
		return IssueRef{}, ErrUnavailable
	}
	return a.snapshot.Source.Ref, nil
}

type runTestStore struct {
	run      Run
	policy   int64
	claimed  bool
	finished RunStatus
	created  int
}

func (s *runTestStore) PolicyVersion(context.Context, string) (int64, error) { return s.policy, nil }

func (s *runTestStore) Create(_ context.Context, actor, key string, source IssueRef) (Run, error) {
	if actor != s.run.Actor || key != runTestKey || source != s.run.Source {
		return Run{}, ErrUnavailable
	}
	s.created++
	return s.run, nil
}

func (s *runTestStore) Find(_ context.Context, actor, id string) (Run, error) {
	if actor != s.run.Actor || id != s.run.ID {
		return Run{}, ErrUnavailable
	}
	return s.run, nil
}

func (s *runTestStore) Claim(context.Context) (Run, bool, error) {
	return s.run, s.claimed, nil
}

func (s *runTestStore) Finish(_ context.Context, _ Run, status RunStatus, outcome Outcome) (bool, error) {
	s.finished = status
	if s.policy != s.run.PolicyVersion {
		return false, nil
	}
	s.run.Status, s.run.Original, s.run.Reason = status, outcome.Original, outcome.Reason
	return true, nil
}

func runTestSetup() (runTestAccess, *runTestStore) {
	catalogue := sampleCatalogue()
	catalogue.snapshot.Source.Ref.ID = runTestIssue
	return runTestAccess{testCatalogue: catalogue}, &runTestStore{policy: 1, claimed: true, run: Run{
		ID: runTestID, Actor: "owner", Source: catalogue.snapshot.Source.Ref, Status: RunWorking, PolicyVersion: 1,
		ExpiresAt: time.Now().Add(time.Minute), LeaseUntil: time.Now().Add(time.Second * 8),
	}}
}

func TestRunWorkerDiscardsStaleOrDisabledJobs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(runTestAccess, *runTestStore)
		wantFinish RunStatus
	}{
		{"changed source", func(a runTestAccess, _ *runTestStore) { a.snapshot.Source.Ref.Revision = "new" }, RunStale},
		{"disabled policy", func(_ runTestAccess, s *runTestStore) { s.policy = 0 }, ""},
		{"expired lease", func(_ runTestAccess, s *runTestStore) { s.run.LeaseUntil = time.Now().Add(-time.Second) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			access, store := runTestSetup()
			tc.mutate(access, store)
			reviewer := NewReviewer(access, providerFunc(func(context.Context, ProviderRequest) ([]byte, error) {
				t.Fatal("ineligible run called the provider")
				return nil, nil
			}))
			runs := NewRuns(access, reviewer, store, func(string) bool { return true })
			worked, err := runs.Work(context.Background())
			if err != nil || !worked || store.finished != tc.wantFinish {
				t.Fatalf("work=%t error=%v finish=%q", worked, err, store.finished)
			}
		})
	}
}

func TestRunViewsStayRequesterScopedAndHideWithdrawnEvidence(t *testing.T) {
	access, store := runTestSetup()
	provider := providerFunc(func(context.Context, ProviderRequest) ([]byte, error) { return nil, ErrProvider })
	runs := NewRuns(access, NewReviewer(access, provider), store, func(string) bool { return true })
	ctx := context.Background()
	view, err := runs.Request(ctx, "owner", runTestIssue, runTestKey)
	if err != nil || view.Status != RunPending || view.ID != runTestID || store.created != 1 {
		t.Fatalf("request = %+v, %v", view, err)
	}
	if _, err := runs.Get(ctx, "other", runTestID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("other actor read = %v", err)
	}
	original := access.snapshot.Candidates[0].Ref
	store.run.Status, store.run.Original, store.run.Reason = RunProposal, &original, "similar_failure"
	view, err = runs.Get(ctx, "owner", runTestID)
	if err != nil || view.OriginalIssue != original.ID || view.Reason != "similar_failure" {
		t.Fatalf("proposal = %+v, %v", view, err)
	}
	access.refuse = len(access.checks) + 1
	view, err = runs.Get(ctx, "owner", runTestID)
	if err != nil || view.Status != RunStale || view.OriginalIssue != "" || view.Reason != "" {
		t.Fatalf("withdrawn proposal = %+v, %v", view, err)
	}
}

type testRunDecisions struct {
	state    DecisionState
	stateErr error
	calls    int
}

func (s *testRunDecisions) State(context.Context, string, string) (DecisionState, error) {
	return s.state, s.stateErr
}

func (s *testRunDecisions) Decide(_ context.Context, _ string, draft DecisionDraft) (DecisionState, error) {
	s.calls++
	if draft.RunID != s.state.RunID || draft.ActionID != s.state.ActionID {
		return DecisionState{}, ErrUnavailable
	}
	if s.state.Choice != "" && s.state.Choice != draft.Choice {
		return DecisionState{}, ErrDecisionConflict
	}
	s.state.Choice = draft.Choice
	return s.state, nil
}

func TestRunDecisionActionOnlyShowsForCurrentProposal(t *testing.T) {
	access, store := runTestSetup()
	runs := NewRuns(access, NewReviewer(access, nil), store, func(string) bool { return true })
	original := access.snapshot.Candidates[0].Ref
	store.run.Status, store.run.Original, store.run.Reason = RunProposal, &original, "similar_failure"
	decisions := &testRunDecisions{state: DecisionState{RunID: runTestID, ActionID: runTestKey, SourceIssue: runTestIssue,
		OriginalIssue: original.ID, ProjectID: original.ProjectID, RelationshipID: "90000000-0000-4000-8000-000000000033"}}
	runs.AttachDecisions(decisions)
	ctx := context.Background()
	view, err := runs.Get(ctx, "owner", runTestID)
	if err != nil || view.Status != RunProposal || view.ActionID != runTestKey {
		t.Fatalf("current proposal = %+v, %v", view, err)
	}
	decisions.stateErr = ErrStale
	view, err = runs.Get(ctx, "owner", runTestID)
	if err != nil || view.Status != RunStale || view.ActionID != "" {
		t.Fatalf("stale proposal = %+v, %v", view, err)
	}
}

func TestRunDecisionResolvesReceiptWithoutPriorIssueRevision(t *testing.T) {
	access, store := runTestSetup()
	runs := NewRuns(&access, NewReviewer(access, nil), store, func(actor string) bool { return actor == "owner" })
	store.run.Status = RunStale
	decisions := &testRunDecisions{state: DecisionState{RunID: runTestID, ActionID: runTestKey, SourceIssue: runTestIssue,
		OriginalIssue: access.snapshot.Candidates[0].Ref.ID, ProjectID: access.snapshot.Source.Ref.ProjectID,
		RelationshipID: "90000000-0000-4000-8000-000000000033"}}
	runs.AttachDecisions(decisions)
	ctx := context.Background()
	draft := DecisionDraft{RunID: runTestID, ActionID: runTestKey, Choice: ApproveDuplicate}
	if _, err := runs.Decide(ctx, "stranger", draft); !errors.Is(err, ErrUnavailable) || decisions.calls != 0 {
		t.Fatalf("other actor decision = %v, %d calls", err, decisions.calls)
	}
	receipt, err := runs.Decide(ctx, "owner", draft)
	if err != nil || receipt.Status != RunApplied || receipt.ActionID != "" || receipt.RelationshipID != decisions.state.RelationshipID {
		t.Fatalf("apply receipt = %+v, %v", receipt, err)
	}
	access.snapshot.Source.Ref.Revision = "new relationship timestamp"
	access.sourceUnavailable = true
	view, err := runs.Get(ctx, "owner", runTestID)
	if err != nil || view != receipt {
		t.Fatalf("current receipt = %+v, %v, want %+v", view, err, receipt)
	}
	draft.Choice = DismissProposal
	if _, err := runs.Decide(ctx, "owner", draft); !errors.Is(err, ErrDecisionConflict) {
		t.Fatalf("competing decision = %v", err)
	}
}
