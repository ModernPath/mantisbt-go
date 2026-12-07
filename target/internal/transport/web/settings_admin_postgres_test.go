package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

func setupSettingsFixture(t *testing.T) (*reportingDB, *Server, string, string, string) {
	t.Helper()
	db := openReportingDB(t)
	for _, mig := range []string{
		"0005_queue_presentation.sql", "0006_filter_compatibility.sql",
		"0014_project_status.sql", "0015_named_views.sql",
		"0016_project_membership_governance.sql", "0017_csv_export_policy.sql",
		"0018_project_metadata_governance.sql", "0019_workflow_policy.sql", "0020_scoped_settings.sql",
	} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON scoped_reporting_settings TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "admin-1", Username: "admin1", Verifier: string(hash), Enabled: true, SiteRole: identity.SiteRoleAdministrator},
		{ID: "mgr-1", Username: "mgr1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjectAdmin(projectstore.NewGovernance(db.pool))
	srv.AttachScopedSettings(app.ScopedSettings{Store: queuestore.NewSettings(db.pool), DefaultPageSize: 20})

	const projID = "11111111-1111-4111-8111-111111111111"
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES ($1, 'Settings Proj', true, false, 'new', 'open', 'private')`, projID)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, 'mgr-1', 70)`, projID)

	login := func(u string) string {
		tok, ok, _ := sessions.Begin(u, testPassword, "")
		if !ok || !sessions.ConfirmRecentProof(tok, testPassword) {
			t.Fatalf("login/confirm %s failed", u)
		}
		return tok
	}
	return db, srv, projID, login("admin1"), login("mgr1")
}

// SR-374-0 criterion c1843bf4-a0b8-4fc0-b16e-d07fc0f9acdd.
func TestScopedSettingsReadPostgres(t *testing.T) {
	_, srv, projID, adminTok, mgrTok := setupSettingsFixture(t)

	// Site admin reads site settings.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "reporting.page_size") {
		t.Fatalf("expected 200 site settings, got %d", rec.Code)
	}

	// Project manager receives 403 on site scope, 200 on own project scope.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-site-admin on site settings, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings?project="+projID, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "filter.export_threshold") {
		t.Fatalf("expected 200 project settings, got %d", rec.Code)
	}
}

// SR-375-0 criterion 3a656789-5b04-48b5-b959-8e485ced6e6e.
func TestScopedSettingsOverridePostgres(t *testing.T) {
	_, srv, projID, _, mgrTok := setupSettingsFixture(t)

	getProof := func() string {
		r := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings/reporting?project="+projID, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET reporting settings failed: %d", w.Code)
		}
		return extractAdminFormProof(t, w.Body.String())
	}
	post := func(vals url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/settings/reporting", strings.NewReader(vals.Encode()))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Out-of-range page size rejected with 422.
	p := getProof()
	if w := post(url.Values{"form_proof": {p}, "project": {projID}, "page_size": {"500"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on out-of-range page_size, got %d", w.Code)
	}

	// Valid override sets project provenance and value 50.
	p = getProof()
	if w := post(url.Values{"form_proof": {p}, "project": {projID}, "page_size": {"50"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid page_size update, got %d", w.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings?project="+projID, nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `data-key="reporting.page_size" data-provenance="project"`) || !strings.Contains(w.Body.String(), "<td>50</td>") {
		t.Fatalf("expected project provenance 50: %s", w.Body.String())
	}

	// Exact-scope restore reverts to default 20.
	p = getProof()
	if w := post(url.Values{"form_proof": {p}, "project": {projID}, "action": {"restore"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on restore, got %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/settings?project="+projID, nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `data-key="reporting.page_size" data-provenance="default"`) || !strings.Contains(w.Body.String(), "<td>20</td>") {
		t.Fatalf("expected default provenance 20 after restore: %s", w.Body.String())
	}
}
