package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-359-0 criterion cec6934b-9b10-4ced-ae7b-28705bc345d0; TestCase 9b13fa49-b0fe-4c0b-855f-4a9107608e48.
func TestProjectMembershipHTTP(t *testing.T) {
	server, firstSession, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/members", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated members route, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/11111111-1111-4111-8111-111111111111/members", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: firstSession})
	rec = httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect to confirm without recent proof, got %d", rec.Code)
	}
}
