package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
)

func TestWebWriteFenceAndCohortGates(t *testing.T) {
	const authority = "pilot.test:8443"
	const origin = "https://" + authority
	sessions, err := identity.New(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, authority, origin)

	// 1. WriteFence blocks mutations with 503.
	srv.AttachMutationGates(true, nil)
	wFence := httptest.NewRecorder()
	if srv.allowMutation(wFence, "actor-a") {
		t.Fatal("expected allowMutation=false under writeFence")
	}
	if wFence.Code != http.StatusServiceUnavailable {
		t.Fatalf("writeFence status = %d, want 503", wFence.Code)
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
