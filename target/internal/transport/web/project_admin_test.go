package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var adminFormProofPattern = regexp.MustCompile(`name="form_proof"\s+value="([^"]+)"`)

func extractAdminFormProof(t *testing.T, body string) string {
	t.Helper()
	m := adminFormProofPattern.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing form_proof in confirmation HTML: %s", body)
	}
	return m[1]
}

// SR-341-0 criterion cd1527d0-cb28-4ebc-a684-d8f7b57ba638; TestCase aa51f9e3-f4b4-4b29-9f93-3ec108376d7d.
func TestProjectAdministrationConfirmationBoundary(t *testing.T) {
	server, firstSession, secondSession := verifyProjectSessions(t)

	// Unauthenticated requests to admin routes must return 401.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated admin index, got %d", rec.Code)
	}

	// Authenticated session without recent proof must redirect 303 to /workspace/admin/confirm without project data.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/workspace/admin/confirm" {
		t.Fatalf("expected 303 to /workspace/admin/confirm without recent proof, got %d (%q)", rec.Code, rec.Header().Get("Location"))
	}

	// GET /workspace/admin/confirm renders fixed confirmation form with single-use form_proof.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/confirm", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /workspace/admin/confirm, got %d", rec.Code)
	}
	formProof := extractAdminFormProof(t, rec.Body.String())

	// Foreign session cannot use firstSession's form_proof.
	form := url.Values{"form_proof": {formProof}, "password": {testPassword}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: secondSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign form_proof, got %d", rec.Code)
	}

	// Bad Origin is rejected with 403.
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Origin, got %d", rec.Code)
	}

	// Valid same-origin POST with own password confirms only firstSession and redirects 303.
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/workspace/admin/projects" {
		t.Fatalf("expected 303 to /workspace/admin/projects after confirmation, got %d (%q)", rec.Code, rec.Header().Get("Location"))
	}

	// Replaying the consumed single-use form_proof returns 403.
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when replaying consumed form_proof, got %d", rec.Code)
	}
}
