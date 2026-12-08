package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestCase: c7146c87-c8ed-4c42-a9fc-81600ae34707 (SR-342-0 / S1)
func TestPrivateNamedViewsHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	// Unauthenticated GET /workspace/views must return 401.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/views", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /workspace/views, got %d", rec.Code)
	}

	// Authenticated GET /workspace/views must return 200.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/views", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authenticated /workspace/views, got %d", rec.Code)
	}

	// POST /workspace/views with is_public=true must be refused with 403.
	form := url.Values{"name": {"Public attempt"}, "is_public": {"true"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/views", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for is_public=true, got %d", rec.Code)
	}
}
