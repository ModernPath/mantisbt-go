package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubMonitorStore struct{}

func (stubMonitorStore) StartMonitoring(context.Context, string, string, string) error { return nil }
func (stubMonitorStore) StopMonitoring(context.Context, string, string, string) error  { return nil }
func (stubMonitorStore) ListMonitors(context.Context, string, string) ([]issues.IssueMonitor, error) {
	return []issues.IssueMonitor{}, nil
}

func TestWebMonitorsOriginAndPayload(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	srv.AttachMonitors(stubMonitorStore{})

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
}
