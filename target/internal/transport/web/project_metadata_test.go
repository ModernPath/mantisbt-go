package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-370-0 criterion 2e2c0884-76c0-4054-9a0b-7dd75a4cb544.
func TestProjectCategoriesVersionsFieldsHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/categories", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated categories route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/categories", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}
