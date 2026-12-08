package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubMonitorStore struct {
	lastTarget string
}

func (s *stubMonitorStore) StartMonitoring(_ context.Context, _, targetActor, _ string) error {
	s.lastTarget = targetActor
	return nil
}
func (s *stubMonitorStore) StopMonitoring(_ context.Context, _, targetActor, _ string) error {
	s.lastTarget = targetActor
	return nil
}
func (s *stubMonitorStore) ListMonitors(context.Context, string, string) ([]issues.IssueMonitor, error) {
	return []issues.IssueMonitor{}, nil
}

func TestWebMonitorsOriginAndPayload(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	store := &stubMonitorStore{}
	srv.AttachMonitors(store)

	req := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/bob", bytes.NewBufferString(`{bad`))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req.Header.Set("Origin", testOrigin)
	rec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec, req) || rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON PUT status = %d, want 400", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodDelete, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/bob", nil)
	req2.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req2.Header.Set("Origin", testOrigin)
	rec2 := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec2, req2) || rec2.Code != http.StatusNoContent {
		t.Fatalf("DELETE monitor status = %d, want 204", rec2.Code)
	}

	// URL-escaped target path is unescaped before passing to MonitorStore.
	req3 := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/alice%40example.com", nil)
	req3.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req3.Header.Set("Origin", testOrigin)
	rec3 := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec3, req3) || rec3.Code != http.StatusNoContent {
		t.Fatalf("escaped target PUT status = %d, want 204", rec3.Code)
	}
	if store.lastTarget != "alice@example.com" {
		t.Fatalf("unescaped target = %q, want %q", store.lastTarget, "alice@example.com")
	}

	// Empty and '/' containing target paths are rejected with 400.
	for _, badTarget := range []string{"", "alice/bob", "alice%2Fbob"} {
		badReq := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/"+badTarget, nil)
		badReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		badReq.Header.Set("Origin", testOrigin)
		badRec := httptest.NewRecorder()
		if !srv.handleMonitorRoute(badRec, badReq) || badRec.Code != http.StatusBadRequest {
			t.Fatalf("bad target %q status = %d, want 400", badTarget, badRec.Code)
		}
	}
}
