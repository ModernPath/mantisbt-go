package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/reporting"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

var compatFormTokenPattern = regexp.MustCompile(`name="form_token"\s+value="([^"]+)"`)

func extractFormToken(t *testing.T, body string) string {
	t.Helper()
	m := compatFormTokenPattern.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("missing form_token in %s", body)
	}
	return m[1]
}

// SR-342-0 criterion 45ea88b9-c10d-4dc7-be74-6e6b75c2a393; TestCase dd603d31-1c1d-49b9-8ea4-a556230e6787.
func TestPrivateNamedViewsPostgres(t *testing.T) {
	db := openReportingDB(t)
	for _, mig := range []string{"0005_queue_presentation.sql", "0006_filter_compatibility.sql", "0014_project_status.sql", "0015_named_views.sql"} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "GRANT INSERT, UPDATE ON workspace_working_filters, workspace_named_filters TO "+db.role)
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "dev-1", Username: "dev1", Verifier: string(hash), Enabled: true},
		{ID: "peer-1", Username: "peer1", Verifier: string(hash), Enabled: true},
		{ID: "viewer-1", Username: "viewer1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	const projID = "11111111-1111-4111-8111-111111111111"
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility)
		VALUES ($1, 'Granite Project', true, true, 'new', 'open', 'public')`, projID)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES
		($1, 'dev-1', 55),
		($1, 'peer-1', 55),
		($1, 'viewer-1', 10)`, projID)

	reader := projectstore.New(db.pool)
	store := queuestore.FilterStore{
		Pool: db.pool,
		AuthorizeProject: func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
			return reader.LookupIn(ctx, tx, actor, scope)
		},
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjects(reader)
	filterCfg, _ := app.PilotCompatibility(20, false)
	if err := srv.AttachCompatibilityFilters(filterCfg, store, nil); err != nil {
		t.Fatal(err)
	}

	login := func(username string) string {
		tok, ok, err := sessions.Begin(username, testPassword, "")
		if err != nil || !ok {
			t.Fatalf("login %s failed", username)
		}
		return tok
	}
	devTok := login("dev1")
	peerTok := login("peer1")
	viewerTok := login("viewer1")

	// Seed dev-1 working filter with search "Granite".
	_, err = store.UpdateWorking(context.Background(), "dev-1", projID, filterCfg.Defaults(false), func(f reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error) {
		f.Search = "Granite"
		return f, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// GET /workspace/views for dev-1 returns form_token.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/views?project="+projID, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: devTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /workspace/views, got %d", rec.Code)
	}
	formToken := extractFormToken(t, rec.Body.String())

	postView := func(tok, tokenVal, scope, name, isPublic string) *httptest.ResponseRecorder {
		form := url.Values{"form_token": {tokenVal}, "project": {scope}, "name": {name}}
		if isPublic != "" {
			form.Set("is_public", isPublic)
		}
		r := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/views", strings.NewReader(form.Encode()))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Below-threshold viewer is refused with 403.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/views?project="+projID, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: viewerTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Save Private View") {
		t.Fatalf("viewer should not see Save Private View form")
	}
	if _, err := store.SaveNamed(context.Background(), "viewer-1", projID, "Viewer Attempt", filterCfg.Defaults(false)); !errors.Is(err, reporting.ErrNamedViewForbidden) {
		t.Fatalf("expected ErrNamedViewForbidden for viewer, got %v", err)
	}

	// is_public=true is refused with 403.
	if w := postView(devTok, formToken, projID, "Public Attempt", "true"); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for is_public=true, got %d", w.Code)
	}

	// Blank and >64-char names return 422.
	if w := postView(devTok, formToken, projID, "   \t\n ", ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for blank name, got %d", w.Code)
	}
	if w := postView(devTok, formToken, projID, strings.Repeat("é", 65), ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for >64 rune name, got %d", w.Code)
	}

	// Valid save succeeds with 303 redirect.
	w := postView(devTok, formToken, projID, "Private Granite View", "")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid save, got %d (%s)", w.Code, w.Body.String())
	}

	// Duplicate name in same (owner_id, scope) returns 422 with zero extra rows.
	if dup := postView(devTok, formToken, projID, "Private Granite View", ""); dup.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for duplicate name, got %d", dup.Code)
	}

	// Peer cannot see dev-1's private view in GET /workspace/views.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/views?project="+projID, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: peerTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Private Granite View") {
		t.Fatalf("peer leaked dev-1 private view")
	}

	// Peer cannot restore dev-1's private view.
	views, err := store.ListNamed(context.Background(), "dev-1", projID)
	if err != nil || len(views) != 1 || views[0].Filter.Search != "Granite" {
		t.Fatalf("unexpected saved views for dev-1: %+v, err=%v", views, err)
	}
	savedID := views[0].ID
	if _, err := store.Named(context.Background(), "peer-1", projID, savedID); !errors.Is(err, reporting.ErrFilterUnavailable) {
		t.Fatalf("expected ErrFilterUnavailable for peer Named, got %v", err)
	}

	// Mutate dev-1 working filter to "Quartz", then RestoreWorking and verify named definition stays "Granite".
	_, err = store.UpdateWorking(context.Background(), "dev-1", projID, filterCfg.Defaults(false), func(f reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error) {
		f.Search = "Quartz"
		return f, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := store.RestoreWorking(context.Background(), "dev-1", projID, savedID)
	if err != nil || restored.Search != "Granite" {
		t.Fatalf("expected restored Search=Granite, got %q (err=%v)", restored.Search, err)
	}
	after, err := store.Named(context.Background(), "dev-1", projID, savedID)
	if err != nil || after.Search != "Granite" {
		t.Fatalf("named definition mutated after restore: %+v", after)
	}
}
