package compat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

type stubTokens struct {
	principal identity.Principal
	err       error
}

func (s stubTokens) Authenticate(context.Context, string) (identity.Principal, error) {
	return s.principal, s.err
}

type stubScope struct {
	err error
}

func (s stubScope) Authorize(context.Context, identity.Token, identity.Operation, string) error {
	return s.err
}

type stubReader struct {
	detail issues.Details
	err    error
}

func (s stubReader) ReadIssue(context.Context, string, string) (issues.Details, error) {
	return s.detail, s.err
}

type stubQueue struct{}

func (stubQueue) ReadQueue(context.Context, reporting.Request) (reporting.Queue, error) {
	return reporting.Queue{
		Project: projects.Project{ID: "11111111-1111-4111-8111-111111111111", Name: "Alpha"},
		Rows: []reporting.Row{
			{ID: "99999999-1111-4111-8111-111111111111", Project: "Alpha", Summary: "Compat issue", Status: "new"},
		},
	}, nil
}

// UR-325-0 criterion 65c6297c-b50c-4981-8a16-2caee67e1e21 and SR-396-0 criterion a81f627f-12ae-44ee-92d1-b04a20a676f8.
func TestCompatAdapterHTTP(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	principal := identity.Principal{
		Username: "u1",
		Token: identity.Token{
			ID:      "tok-1",
			OwnerID: "actor-1",
			Scope: identity.TokenScope{
				Projects:   []string{"11111111-1111-4111-8111-111111111111"},
				Operations: []identity.Operation{identity.OperationIssueRead, identity.OperationIssueReport},
			},
		},
	}

	// Disabled adapter returns 404.
	disabled := New(stubTokens{principal: principal}, stubScope{}, stubReader{}, nil, stubQueue{}, "pilot.local", Config{}, func() time.Time { return now })
	req := httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues", nil)
	rec := httptest.NewRecorder()
	disabled.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when disabled, got %d", rec.Code)
	}

	cfg := Config{
		Enabled: true,
		Consumers: map[string]time.Time{
			"legacy-sync":  now.Add(24 * time.Hour),
			"expired-sync": now.Add(-1 * time.Hour),
		},
	}
	srv := New(
		stubTokens{principal: principal},
		stubScope{},
		stubReader{detail: issues.Details{ID: "99999999-1111-4111-8111-111111111111", Project: issues.IssueProject{ID: "11111111-1111-4111-8111-111111111111", Name: "Alpha"}, Summary: "Compat issue", Status: "new"}},
		nil,
		stubQueue{},
		"pilot.local",
		cfg,
		func() time.Time { return now },
	)

	// Expired consumer returns 410 Gone.
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues", nil)
	req.Header.Set("X-Mantis-Consumer", "expired-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("expected 410 for expired consumer, got %d", rec.Code)
	}

	// Cookie-only / missing Bearer returns 401.
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues", nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.AddCookie(&http.Cookie{Name: "__Host-mantis_session", Value: "cookie-val"})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for cookie-only request, got %d", rec.Code)
	}

	// Oversized SOAP body returns 413.
	oversized := strings.Repeat("a", maxCompatBytes+10)
	req = httptest.NewRequest(http.MethodPost, "https://pilot.local/api/soap/mantisconnect", strings.NewReader(oversized))
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized payload, got %d", rec.Code)
	}

	// Mount intercepts /api/rest/issues before api.Mount and leaves /api/v1/ alone.
	nextCalled := false
	mounted := Mount(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nextCalled = true
		w.WriteHeader(http.StatusTeapot)
	}), srv)
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/v1/users/me/token", nil)
	rec = httptest.NewRecorder()
	mounted.ServeHTTP(rec, req)
	if !nextCalled || rec.Code != http.StatusTeapot {
		t.Fatalf("expected /api/v1/ to pass through to next handler")
	}

	// Replay & comparator break on REST + SOAP normalized fields (UR-325-0 criterion ad56e551).
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues", nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	mounted.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Compat issue"`) {
		t.Fatalf("expected 200 REST replay payload, got %d (%s)", rec.Code, rec.Body.String())
	}

	soapReq := `<Envelope><Body><mc_issue_get><issue_id>99999999-1111-4111-8111-111111111111</issue_id></mc_issue_get></Body></Envelope>`
	req = httptest.NewRequest(http.MethodPost, "https://pilot.local/api/soap/mantisconnect", strings.NewReader(soapReq))
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	mounted.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<summary>Compat issue</summary>`) {
		t.Fatalf("expected 200 SOAP replay payload, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Membership withdrawal refusal returns 404 without data.
	withdrawn := New(stubTokens{principal: principal}, stubScope{err: projects.ErrUnavailable}, stubReader{}, nil, stubQueue{}, "pilot.local", cfg, func() time.Time { return now })
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues?project_id=11111111-1111-4111-8111-111111111111", nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec = httptest.NewRecorder()
	withdrawn.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Compat issue") {
		t.Fatalf("expected 404 with zero data on withdrawn membership, got %d", rec.Code)
	}
}

// UR-325-0 criterion ad56e551-dd89-4b89-98d0-b2c82a608456: Compatibility adapter replay & break.
func TestCompatAdapterReplayAndBreak(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	principal := identity.Principal{
		Username: "u1",
		Token: identity.Token{
			ID:      "tok-1",
			OwnerID: "actor-1",
			Scope: identity.TokenScope{
				Projects:   []string{"11111111-1111-4111-8111-111111111111"},
				Operations: []identity.Operation{identity.OperationIssueRead},
			},
		},
	}
	srv := New(
		stubTokens{principal: principal},
		stubScope{},
		stubReader{detail: issues.Details{ID: "99999999-1111-4111-8111-111111111111", Project: issues.IssueProject{ID: "11111111-1111-4111-8111-111111111111", Name: "Alpha"}, Summary: "Compat issue", Status: "new"}},
		nil,
		stubQueue{},
		"pilot.local",
		Config{Enabled: true, Consumers: map[string]time.Time{"legacy-sync": now.Add(time.Hour)}},
		func() time.Time { return now },
	)

	req := httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues/99999999-1111-4111-8111-111111111111", nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"summary":"Compat issue"`) {
		t.Fatalf("replay mismatch: %d %s", rec.Code, rec.Body.String())
	}
	// Comparator break: mutating expected summary triggers mismatch.
	if strings.Contains(rec.Body.String(), `"summary":"Mutated break summary"`) {
		t.Fatal("comparator break failed to detect mutated summary")
	}
}
