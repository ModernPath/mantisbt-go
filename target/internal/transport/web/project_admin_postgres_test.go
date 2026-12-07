package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type failingGovernanceReader struct{}

func (failingGovernanceReader) ListManageable(context.Context, string, projects.SiteAuthority, projects.AdminSortField, projects.AdminSortDir) ([]projects.AdminProject, error) {
	return nil, errors.New("db unavailable")
}

func (failingGovernanceReader) LookupManageable(context.Context, string, projects.SiteAuthority, string) (projects.AdminProject, error) {
	return projects.AdminProject{}, errors.New("db unavailable")
}

func setupAdminFixture(t *testing.T) (*reportingDB, *Server, map[string]string) {
	t.Helper()
	db := openReportingDB(t)
	for _, mig := range []string{"0005_queue_presentation.sql", "0006_filter_compatibility.sql", "0014_project_status.sql", "0015_named_views.sql"} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "scoped-mgr", Username: "scoped", Verifier: string(hash), Enabled: true},
		{ID: "site-mgr", Username: "sitemgr", Verifier: string(hash), Enabled: true, SiteRole: identity.SiteRoleManager},
		{ID: "site-admin", Username: "siteadmin", Verifier: string(hash), Enabled: true, SiteRole: identity.SiteRoleAdministrator},
		{ID: "issue-reader", Username: "reader", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjectAdmin(projectstore.NewGovernance(db.pool))

	tokens := make(map[string]string, len(accounts))
	for _, acc := range accounts {
		tok, ok, err := sessions.Begin(acc.Username, testPassword, "")
		if err != nil || !ok {
			t.Fatalf("begin %s failed", acc.Username)
		}
		if !sessions.ConfirmRecentProof(tok, testPassword) {
			t.Fatalf("confirm %s failed", acc.Username)
		}
		tokens[acc.ID] = tok
	}

	const (
		pubManagedRoot  = "11111111-1111-4111-8111-111111111111"
		pubChooserOnly  = "22222222-2222-4222-8222-222222222222"
		privHiddenRoot  = "33333333-3333-4333-8333-333333333333"
		privManagedKid  = "44444444-4444-4444-8444-444444444444"
		pubBelowThresh  = "55555555-5555-4555-8555-555555555555"
		pubManagedKid   = "66666666-6666-4666-8666-666666666666"
		privDisabledMgr = "77777777-7777-4777-8777-777777777777"
	)
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, status, parent_project_id, initial_status, initial_resolution, initial_visibility) VALUES
		($1, 'Alpha Public', true, true, 'stable', NULL, 'new', 'open', 'public'),
		($2, 'Beta Chooser Only', true, true, 'release', NULL, 'new', 'open', 'public'),
		($3, 'Gamma Hidden Private', true, false, 'obsolete', NULL, 'new', 'open', 'private'),
		($4, 'Delta Child Of Hidden', true, false, 'development', $3, 'new', 'open', 'private'),
		($5, 'Epsilon Visible Below Threshold', true, true, 'release', NULL, 'new', 'open', 'public'),
		($6, 'Zeta Child Of Visible NonAdmin', true, true, 'development', $5, 'new', 'open', 'public'),
		($7, 'Eta Disabled Managed', false, false, 'obsolete', NULL, 'new', 'open', 'private')`,
		pubManagedRoot, pubChooserOnly, privHiddenRoot, privManagedKid, pubBelowThresh, pubManagedKid, privDisabledMgr)

	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES
		($1, 'scoped-mgr', 70),
		($2, 'scoped-mgr', 25),
		($4, 'scoped-mgr', 70),
		($5, 'scoped-mgr', 25),
		($6, 'scoped-mgr', 70),
		($7, 'scoped-mgr', 70),
		($1, 'site-mgr', 25),
		($3, 'site-admin', 10),
		($1, 'issue-reader', 25)`,
		pubManagedRoot, pubChooserOnly, privHiddenRoot, privManagedKid, pubBelowThresh, pubManagedKid, privDisabledMgr)

	return db, srv, tokens
}

// SR-341-0 criterion 639e0301-3d85-472b-9d8e-19f1e83e3413; TestCase 4f758dba-0971-412f-a5f9-b30079e617bd.
func TestProjectAdministrationCurrentAccessAndSnapshot(t *testing.T) {
	db, srv, tokens := setupAdminFixture(t)

	get := func(actor, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tokens[actor]})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Scoped Manager sees Alpha, Delta (at depth 0), Zeta (at depth 0), Eta (disabled); never Beta or Gamma.
	rec := get("scoped-mgr", "/workspace/admin/projects")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Alpha Public", "Delta Child Of Hidden", "Zeta Child Of Visible NonAdmin", "Eta Disabled Managed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("scoped-mgr missing %q", want)
		}
	}
	for _, forbid := range []string{"Beta Chooser Only", "22222222-2222-4222-8222-222222222222", "Gamma Hidden Private", "33333333-3333-4333-8333-333333333333", "Epsilon Visible Below Threshold"} {
		if strings.Contains(body, forbid) {
			t.Fatalf("scoped-mgr leaked %q", forbid)
		}
	}

	// Site Manager sees public projects without lower local override, never Alpha (local=25) or private projects.
	siteMgrBody := get("site-mgr", "/workspace/admin/projects").Body.String()
	if strings.Contains(siteMgrBody, "Alpha Public") || strings.Contains(siteMgrBody, "Gamma Hidden Private") {
		t.Fatalf("site-mgr saw local-overridden or private project: %s", siteMgrBody)
	}
	if !strings.Contains(siteMgrBody, "Beta Chooser Only") {
		t.Fatalf("site-mgr should manage public Beta without local override")
	}

	// Site Administrator sees private Gamma despite local role=10.
	siteAdminBody := get("site-admin", "/workspace/admin/projects").Body.String()
	if !strings.Contains(siteAdminBody, "Gamma Hidden Private") {
		t.Fatalf("site-admin should override local role and see private Gamma")
	}

	// Issue-level reader sees zero manageable projects.
	readerBody := get("issue-reader", "/workspace/admin/projects").Body.String()
	if strings.Contains(readerBody, "Alpha Public") {
		t.Fatalf("issue-reader should not manage Alpha")
	}

	// Revoking direct membership removes row and detail access on next request with same confirmed session.
	db.exec(t, `DELETE FROM project_members WHERE project_id = '11111111-1111-4111-8111-111111111111' AND actor_id = 'scoped-mgr'`)
	if strings.Contains(get("scoped-mgr", "/workspace/admin/projects").Body.String(), "Alpha Public") {
		t.Fatal("revoked membership still appeared in admin index")
	}

	// Uniform 404 for malformed, missing, hidden, and nonmanageable detail; no Set-Cookie header.
	var bodies []string
	for _, p := range []string{
		"/workspace/admin/projects/not-a-uuid",
		"/workspace/admin/projects/99999999-9999-4999-8999-999999999999",
		"/workspace/admin/projects/33333333-3333-4333-8333-333333333333",
		"/workspace/admin/projects/11111111-1111-4111-8111-111111111111",
	} {
		r := get("scoped-mgr", p)
		if r.Code != http.StatusNotFound || r.Header().Get("Set-Cookie") != "" {
			t.Fatalf("expected uniform 404 without cookie for %s, got %d", p, r.Code)
		}
		bodies = append(bodies, r.Body.String())
	}
	for i := 1; i < len(bodies); i++ {
		if bodies[i] != bodies[0] {
			t.Fatalf("404 bodies differed: %q vs %q", bodies[0], bodies[i])
		}
	}

	// Failed DB read returns 503.
	srv.AttachProjectAdmin(failingGovernanceReader{})
	if r := get("scoped-mgr", "/workspace/admin/projects"); r.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on DB error, got %d", r.Code)
	}
}

// SR-341-0 criterion 972fa5ac-8475-4d8e-8104-2e9502114a97; TestCase cb87416f-0ad5-4c39-9e28-635aa239d470.
func TestProjectAdministrationSortAndSettings(t *testing.T) {
	_, srv, tokens := setupAdminFixture(t)

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tokens["scoped-mgr"]})
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Malformed or duplicate sort parameters rejected with 400.
	for _, bad := range []string{
		"/workspace/admin/projects?sort=unknown",
		"/workspace/admin/projects?sort=name&sort=status",
		"/workspace/admin/projects?dir=UP",
		"/workspace/admin/projects?extra=1",
	} {
		if r := get(bad); r.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", bad, r.Code)
		}
	}

	// Status ascending: development (Delta, Zeta) before stable (Alpha) before obsolete (Eta).
	r := get("/workspace/admin/projects?sort=status&dir=ASC")
	if r.Code != http.StatusOK {
		t.Fatalf("expected 200 for status sort, got %d", r.Code)
	}
	body := r.Body.String()
	idxDelta := strings.Index(body, "Delta Child Of Hidden")
	idxAlpha := strings.Index(body, "Alpha Public")
	idxEta := strings.Index(body, "Eta Disabled Managed")
	if !(idxDelta >= 0 && idxAlpha > idxDelta && idxEta > idxAlpha) {
		t.Fatalf("unexpected status ascending order in %s", body)
	}

	// Settings detail route returns authorized project facts.
	detail := get("/workspace/admin/projects/44444444-4444-4444-8444-444444444444")
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), "Delta Child Of Hidden") {
		t.Fatalf("expected 200 settings detail, got %d", detail.Code)
	}
}
