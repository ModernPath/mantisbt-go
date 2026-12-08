package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-372-0 criterion 29efcc07-73c6-4c7b-b0c8-5a06e7c39353.
func TestWorkflowPolicyWriteHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/workflow", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated workflow route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/workflow", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}

// SR-373-0 criterion 80b832f8-7510-4f43-9fa2-9f895f61e5ae.
func TestEffectiveWorkflowReadHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/workflow/effective", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated effective workflow route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/workflow/effective", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}
