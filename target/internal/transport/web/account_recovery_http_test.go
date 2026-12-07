package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-376-0 criterion a90bf7fd-91c2-4046-a06e-4323edf5aa42.
func TestAccountRecoveryHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	// Unauthenticated GET /workspace/account/recovery renders form (503 when DB is unconfigured, 200 when wired).
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/recovery", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatalf("expected recovery route to be registered (non-404), got 404")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when recovery store is unconfigured, got %d", rec.Code)
	}

	// Authenticated GET /workspace/account/password without DB returns 503 (never 404).
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/password", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when recovery store is unconfigured on password route, got %d", rec.Code)
	}

	// Unauthenticated GET /workspace/account/password returns 401.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/password", nil)
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /workspace/account/password, got %d", rec.Code)
	}
}
