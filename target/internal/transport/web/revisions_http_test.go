package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubRevisionStore struct{}

func (stubRevisionStore) ListIssueFieldRevisions(context.Context, string, string, string, int64, int) ([]issues.FieldRevision, error) {
	return []issues.FieldRevision{}, nil
}
func (stubRevisionStore) ListNoteRevisions(context.Context, string, string, string, int64, int) ([]issues.NoteRevision, error) {
	return []issues.NoteRevision{}, nil
}

func TestWebRevisionsRoutes(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	srv.AttachRevisions(stubRevisionStore{})

	req := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	rec := httptest.NewRecorder()
	if !srv.handleRevisionRoute(rec, req) || rec.Code != http.StatusOK {
		t.Fatalf("GET issue revisions status = %d, want 200", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions", nil)
	rec2 := httptest.NewRecorder()
	if !srv.handleRevisionRoute(rec2, req2) || rec2.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET note revisions status = %d, want 401", rec2.Code)
	}
}
