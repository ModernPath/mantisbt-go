package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-371-0 criterion 10ad3422-b66f-4616-ba8e-20738d2964c2.
func TestAccountAdministrationHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/accounts", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated accounts route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/accounts", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}
