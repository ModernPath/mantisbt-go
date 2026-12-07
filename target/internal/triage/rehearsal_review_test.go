package triage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type testCatalogue struct {
	snapshot Snapshot
	actors   []string
	checks   [][]IssueRef
	refuse   int
}

func (c *testCatalogue) Read(_ context.Context, actor, issueID string) (Snapshot, error) {
	c.actors = append(c.actors, actor)
	if issueID != c.snapshot.Source.Ref.ID {
		return Snapshot{}, ErrUnavailable
	}
	return c.snapshot, nil
}

func (c *testCatalogue) Current(_ context.Context, actor string, source IssueRef, refs []IssueRef) (bool, error) {
	c.actors = append(c.actors, actor)
	c.checks = append(c.checks, append([]IssueRef(nil), refs...))
	return len(c.checks) != c.refuse && source == c.snapshot.Source.Ref, nil
}

type providerFunc func(context.Context, ProviderRequest) ([]byte, error)

func (f providerFunc) Review(ctx context.Context, request ProviderRequest) ([]byte, error) {
	return f(ctx, request)
}

func sampleCatalogue() *testCatalogue {
	return &testCatalogue{snapshot: Snapshot{
		Source: Evidence{Ref: IssueRef{"hidden-source-id", "hidden-project-id", "source-r1"},
			Summary: "<b>Queue</b> fails loading duplicate entry", Description: "Confidential contacts alex@example.test or https://example.test/secret"},
		Candidates: []Evidence{
			{Ref: IssueRef{"hidden-candidate-id", "hidden-project-id", "candidate-r1"}, Summary: "Duplicate queue entry", Description: "Queue fails loading duplicate entry"},
			{Ref: IssueRef{"hidden-other-id", "hidden-project-id", "other-r1"}, Summary: "Queue layout changed", Description: "Updated layout"},
		},
	}}
}

func TestReviewUsesScopedOpaqueEvidenceAndRechecksBothBoundaries(t *testing.T) {
	catalogue := sampleCatalogue()
	var tokens []string
	provider := providerFunc(func(ctx context.Context, request ProviderRequest) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("provider did not receive a deadline")
		}
		if len(catalogue.checks) == 0 || request.Source.Token != "" || len(request.Candidates) != 2 {
			t.Fatalf("provider dispatch with checks %v, request %+v", catalogue.checks, request)
		}
		token := request.Candidates[0].Token
		if token == "" || token == request.Candidates[1].Token {
			t.Fatalf("evidence tokens are empty or duplicate: %+v", request.Candidates)
		}
		tokens = append(tokens, token)
		payload, err := json.Marshal(request)
		if err != nil {
			return nil, err
		}
		for _, forbidden := range []string{"hidden-", "source-r1", "candidate-r1", "alex@example", "example.test", "<b>"} {
			if strings.Contains(string(payload), forbidden) {
				t.Fatalf("outbound payload contains %q: %s", forbidden, payload)
			}
		}
		return json.Marshal(map[string]string{"kind": "duplicate", "token": token, "reason": "similar_failure"})
	})
	reviewer := NewReviewer(catalogue, provider)
	for range 2 {
		out, err := reviewer.Review(context.Background(), "maintainer", catalogue.snapshot.Source.Ref.ID)
		if err != nil || out.Source != catalogue.snapshot.Source.Ref || out.Original == nil || *out.Original != catalogue.snapshot.Candidates[0].Ref || out.Reason != "similar_failure" {
			t.Fatalf("review = %+v, %v", out, err)
		}
	}
	if tokens[0] == tokens[1] {
		t.Fatal("evidence token was reused in a later review")
	}
	first := catalogue.snapshot.Candidates[0].Ref
	second := catalogue.snapshot.Candidates[1].Ref
	want := [][]IssueRef{{first, second}, {first}, {first, second}, {first}}
	if !reflect.DeepEqual(catalogue.checks, want) {
		t.Fatalf("freshness checks = %v, want %v", catalogue.checks, want)
	}
	for _, actor := range catalogue.actors {
		if actor != "maintainer" {
			t.Fatalf("catalogue called as %q", actor)
		}
	}
}

func TestReviewSuppressesOutcomesOnRevocationOrUnknownEvidence(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		refuse int
		body   string
		want   error
		calls  int
	}{
		{"withdrawn before dispatch", 1, `{"kind":"no_match"}`, ErrStale, 0},
		{"withdrawn after provider", 2, `{"kind":"no_match"}`, ErrStale, 1},
		{"invented citation", 0, `{"kind":"duplicate","token":"fabricated","reason":"similar_failure"}`, ErrProvider, 1},
		{"clean no-match", 0, `{"kind":"no_match"}`, nil, 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			catalogue := sampleCatalogue()
			catalogue.refuse = scenario.refuse
			calls := 0
			reviewer := NewReviewer(catalogue, providerFunc(func(context.Context, ProviderRequest) ([]byte, error) {
				calls++
				return []byte(scenario.body), nil
			}))
			out, err := reviewer.Review(context.Background(), "maintainer", catalogue.snapshot.Source.Ref.ID)
			if !errors.Is(err, scenario.want) || calls != scenario.calls || out.Original != nil || out.Reason != "" {
				t.Fatalf("review = %+v, %v, provider calls = %d", out, err, calls)
			}
			if scenario.want != nil && out.Source != (IssueRef{}) {
				t.Fatalf("refusal disclosed source: %+v", out)
			}
		})
	}
}

func TestReviewFailsClosedOnOutOfScopeCatalogueInput(t *testing.T) {
	catalogue := sampleCatalogue()
	catalogue.snapshot.Candidates[0].Ref.ProjectID = "other-project"
	reviewer := NewReviewer(catalogue, providerFunc(func(context.Context, ProviderRequest) ([]byte, error) {
		t.Fatal("dispatched an out-of-scope issue")
		return nil, nil
	}))
	if _, err := reviewer.Review(context.Background(), "maintainer", catalogue.snapshot.Source.Ref.ID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestReviewSkipsProviderWithoutCandidates(t *testing.T) {
	catalogue := sampleCatalogue()
	catalogue.snapshot.Candidates = nil
	reviewer := NewReviewer(catalogue, providerFunc(func(context.Context, ProviderRequest) ([]byte, error) {
		t.Fatal("called provider without an eligible candidate")
		return nil, nil
	}))
	outcome, err := reviewer.Review(context.Background(), "maintainer", catalogue.snapshot.Source.Ref.ID)
	if err != nil || outcome.Source != catalogue.snapshot.Source.Ref || outcome.Original != nil || len(catalogue.checks) != 1 {
		t.Fatalf("no-candidate review = %+v, %v, checks = %v", outcome, err, catalogue.checks)
	}
}

func TestReviewSuppressesProviderResultAfterCancellation(t *testing.T) {
	catalogue := sampleCatalogue()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reviewer := NewReviewer(catalogue, providerFunc(func(context.Context, ProviderRequest) ([]byte, error) {
		cancel()
		return []byte(`{"kind":"no_match"}`), nil
	}))
	outcome, err := reviewer.Review(ctx, "maintainer", catalogue.snapshot.Source.Ref.ID)
	if !errors.Is(err, ErrProvider) || outcome != (Outcome{}) || len(catalogue.checks) != 1 {
		t.Fatalf("canceled review = %+v, %v, checks = %v", outcome, err, catalogue.checks)
	}
}
