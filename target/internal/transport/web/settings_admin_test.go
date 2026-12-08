package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-374-0 criterion f6a2a55f-e841-4d94-81d7-26b45ade7dca.
func TestScopedSettingsReadHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated settings route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}

// SR-375-0 criterion cde5d50e-1386-4f4f-9ef4-a053c7b5fd21.
func TestScopedSettingsOverrideHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings/reporting", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated settings/reporting route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings/reporting", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}
