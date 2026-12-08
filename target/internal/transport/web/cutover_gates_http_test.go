package web

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
)

type stubWebTokens struct{}

func (stubWebTokens) Protected(string) bool { return false }
func (stubWebTokens) Projects(context.Context, string) ([]identity.ProjectRef, error) {
	return nil, nil
}
func (stubWebTokens) List(context.Context, string) ([]identity.Token, error) { return nil, nil }
func (stubWebTokens) Create(context.Context, identity.CreateRequest) (identity.Issued, error) {
	return identity.Issued{}, nil
}
func (stubWebTokens) Revoke(context.Context, string, string) (identity.Token, error) {
	return identity.Token{}, nil
}

func TestWebWriteFenceAndCohortGates(t *testing.T) {
	const authority = "pilot.test:8443"
	const origin = "https://" + authority
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := identity.New([]identity.Account{{
		ID:          "actor-a",
		Username:    "alice",
		DisplayName: "Alice",
		Verifier:    string(hash),
		Enabled:     true,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	binding, _, err := sessions.Begin("alice", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, authority, origin)
	srv.AttachAPITokens(stubWebTokens{})

	// 1. WriteFence blocks authenticated same-origin POST /workspace/account/api-tokens with 503.
	srv.AttachMutationGates(true, nil)
	rMutate := httptest.NewRequest(http.MethodPost, origin+"/workspace/account/api-tokens", strings.NewReader("name=k"))
	rMutate.TLS = &tls.ConnectionState{}
	rMutate.Header.Set("Origin", origin)
	rMutate.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rMutate.AddCookie(&http.Cookie{Name: sessionCookie, Value: binding})
	wMutate := httptest.NewRecorder()
	srv.ServeHTTP(wMutate, rMutate)
	if wMutate.Code != http.StatusServiceUnavailable {
		t.Fatalf("writeFence POST %s: got %d, want 503 (%s)", apiTokensPath, wMutate.Code, wMutate.Body.String())
	}

	// Sign-out POST is exempt from writeFence (returns 400/303/401 on missing session, never 503).
	rSignOut := httptest.NewRequest(http.MethodPost, origin+"/workspace/sign-out", nil)
	rSignOut.TLS = &tls.ConnectionState{}
	wSignOut := httptest.NewRecorder()
	srv.ServeHTTP(wSignOut, rSignOut)
	if wSignOut.Code == http.StatusServiceUnavailable {
		t.Fatalf("sign-out must be exempt from writeFence, got 503")
	}

	// 2. CohortGate allows actor-a, blocks actor-b with 403, and exempts sign-in/sign-out.
	srv.AttachMutationGates(false, func(actorID string) bool { return actorID == "actor-a" })

	wAllow := httptest.NewRecorder()
	if !srv.allowMutation(wAllow, "actor-a") {
		t.Fatal("expected allowMutation=true for cohort actor-a")
	}
	wDeny := httptest.NewRecorder()
	if srv.allowMutation(wDeny, "actor-b") {
		t.Fatal("expected allowMutation=false for non-cohort actor-b")
	}
	if wDeny.Code != http.StatusForbidden {
		t.Fatalf("non-cohort status = %d, want 403", wDeny.Code)
	}

	rSignIn := httptest.NewRequest(http.MethodPost, origin+"/workspace/sign-in", strings.NewReader("username=bob&password=bad"))
	rSignIn.TLS = &tls.ConnectionState{}
	rSignIn.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rSignIn.Header.Set("Origin", origin)
	wSignIn := httptest.NewRecorder()
	srv.ServeHTTP(wSignIn, rSignIn)
	if wSignIn.Code == http.StatusForbidden || wSignIn.Code == http.StatusServiceUnavailable {
		t.Fatalf("sign-in must be exempt from cohort/writeFence gates, got %d", wSignIn.Code)
	}
}
