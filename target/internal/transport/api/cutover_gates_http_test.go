package api_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/operations"
	"mantisbtmodern.local/pilot/internal/transport/api"
)

type stubGateTokens struct{}

func (stubGateTokens) Authenticate(_ context.Context, value string) (identity.Principal, error) {
	switch value {
	case "tok-cohort":
		return identity.Principal{Username: "alice", Token: identity.Token{ID: "t1", OwnerID: "actor-a"}}, nil
	case "tok-other":
		return identity.Principal{Username: "bob", Token: identity.Token{ID: "t2", OwnerID: "actor-b"}}, nil
	default:
		return identity.Principal{}, identity.ErrTokenNotFound
	}
}

func (stubGateTokens) Create(context.Context, identity.CreateRequest) (identity.Issued, error) {
	return identity.Issued{Token: identity.Token{ID: "t-new", OwnerID: "actor-a", Name: "new"}, Value: "plain"}, nil
}

func (stubGateTokens) Revoke(context.Context, string, string) (identity.Token, error) {
	return identity.Token{}, nil
}

type stubGateProfiles struct{}

func (stubGateProfiles) Profile(actorID string) (identity.Profile, bool) {
	return identity.Profile{Username: actorID, DisplayName: actorID}, true
}

func TestWriteFenceBlocksMutationsAllowsReads(t *testing.T) {
	srv := api.New(stubGateTokens{}, nil, authority, api.Options{
		Profiles:   stubGateProfiles{},
		WriteFence: true,
	})

	// Mutating POST -> 503 unavailable.
	rPost := httptest.NewRequest(http.MethodPost, origin+"/api/v1/users/me/token", strings.NewReader(`{"name":"k"}`))
	rPost.TLS = &tls.ConnectionState{}
	rPost.Header.Set("Authorization", "Bearer tok-cohort")
	wPost := httptest.NewRecorder()
	srv.ServeHTTP(wPost, rPost)
	if wPost.Code != http.StatusServiceUnavailable {
		t.Fatalf("write fence POST: got %d, want 503 (%s)", wPost.Code, wPost.Body.String())
	}

	// Read GET -> 200.
	rGet := httptest.NewRequest(http.MethodGet, origin+"/api/v1/users/me", nil)
	rGet.TLS = &tls.ConnectionState{}
	rGet.Header.Set("Authorization", "Bearer tok-cohort")
	wGet := httptest.NewRecorder()
	srv.ServeHTTP(wGet, rGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("write fence GET: got %d, want 200", wGet.Code)
	}
}

func TestPilotCohortMutationGateOnAPI(t *testing.T) {
	cfg, err := operations.ParseCohortConfig(func(k string) string {
		switch k {
		case "MANTIS_PILOT_COHORT_MODE":
			return "pilot"
		case "MANTIS_PILOT_COHORT_ACTORS":
			return "actor-a"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("ParseCohortConfig: %v", err)
	}

	srv := api.New(stubGateTokens{}, nil, authority, api.Options{
		Profiles:   stubGateProfiles{},
		CohortGate: cfg.Allows,
	})

	// Cohort actor-a -> 201.
	rA := httptest.NewRequest(http.MethodPost, origin+"/api/v1/users/me/token", strings.NewReader(`{"name":"k"}`))
	rA.TLS = &tls.ConnectionState{}
	rA.Header.Set("Authorization", "Bearer tok-cohort")
	wA := httptest.NewRecorder()
	srv.ServeHTTP(wA, rA)
	if wA.Code != http.StatusCreated {
		t.Fatalf("cohort actor-a POST: got %d, want 201 (%s)", wA.Code, wA.Body.String())
	}

	// Non-cohort actor-b -> 403.
	rB := httptest.NewRequest(http.MethodPost, origin+"/api/v1/users/me/token", strings.NewReader(`{"name":"k"}`))
	rB.TLS = &tls.ConnectionState{}
	rB.Header.Set("Authorization", "Bearer tok-other")
	wB := httptest.NewRecorder()
	srv.ServeHTTP(wB, rB)
	if wB.Code != http.StatusForbidden {
		t.Fatalf("non-cohort actor-b POST: got %d, want 403 (%s)", wB.Code, wB.Body.String())
	}
}
