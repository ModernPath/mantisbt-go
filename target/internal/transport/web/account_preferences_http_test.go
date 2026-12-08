package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-377-0 criteria 769c25de-a096-4619-ab1f-ae70b300511c and c094f478-3a4e-4748-a7e7-eec342589bd2.
func TestAccountPreferencesHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	// Unauthenticated GET /workspace/account/preferences returns 401.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/preferences", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated GET /workspace/account/preferences, got %d", rec.Code)
	}

	// Authenticated GET /workspace/account/preferences without DB returns 503 (not 404).
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/preferences", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when preferences store is unconfigured, got %d", rec.Code)
	}
}
