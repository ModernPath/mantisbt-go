package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	issuestore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func setupWorkflowFixture(t *testing.T) (*reportingDB, *Server, string, string, string) {
	t.Helper()
	db := openReportingDB(t)
	for _, mig := range []string{
		"0005_queue_presentation.sql", "0006_filter_compatibility.sql",
		"0007_project_status.sql", "0008_named_views.sql",
		"0009_project_membership_governance.sql", "0010_csv_export_policy.sql",
		"0011_project_metadata_governance.sql", "0012_workflow_policy.sql", "0013_scoped_settings.sql",
	} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON workflow_policies TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "mgr-1", Username: "mgr1", Verifier: string(hash), Enabled: true},
		{ID: "rep-1", Username: "rep1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjectAdmin(projectstore.NewGovernance(db.pool))
	srv.AttachWorkflowAdmin(issuestore.NewWorkflow(db.pool))

	const projID = "11111111-1111-4111-8111-111111111111"
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES ($1, 'WF Proj', true, false, 'new', 'open', 'private')`, projID)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, 'mgr-1', 70), ($1, 'rep-1', 25)`, projID)

	login := func(u string) string {
		tok, ok, _ := sessions.Begin(u, testPassword, "")
		if !ok || !sessions.ConfirmRecentProof(tok, testPassword) {
			t.Fatalf("login/confirm %s failed", u)
		}
		return tok
	}
	return db, srv, projID, login("mgr1"), login("rep1")
}

// SR-372-0 criterion 7a1028e8-0aac-4633-a97f-77c56313f1eb.
func TestWorkflowPolicyWritePostgres(t *testing.T) {
	_, srv, projID, mgrTok, _ := setupWorkflowFixture(t)

	getProof := func() string {
		rc := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/confirm", nil)
		rc.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
		wc := httptest.NewRecorder()
		srv.ServeHTTP(wc, rc)
		return extractAdminFormProof(t, wc.Body.String())
	}

	r0 := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow/effective", nil)
	r0.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	w0 := httptest.NewRecorder()
	srv.ServeHTTP(w0, r0)
	if w0.Code != http.StatusOK || !strings.Contains(w0.Body.String(), `data-provenance="default"`) {
		t.Fatalf("expected 200 default provenance, got %d (%s)", w0.Code, w0.Body.String())
	}

	post := func(vals url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow", strings.NewReader(vals.Encode()))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Invalid threshold (99) rejected with 422.
	p := getProof()
	if w := post(url.Values{"form_proof": {p}, "transitions": {`{"new":["resolved"]}`}, "update_threshold": {"99"}, "resolve_threshold": {"55"}, "close_threshold": {"70"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on invalid threshold, got %d", w.Code)
	}

	// Valid override updates provenance to "project".
	p = getProof()
	if w := post(url.Values{"form_proof": {p}, "transitions": {`{"new":["resolved"]}`}, "update_threshold": {"40"}, "resolve_threshold": {"55"}, "close_threshold": {"70"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid workflow update, got %d (%s)", w.Code, w.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow/effective", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `data-provenance="project"`) {
		t.Fatalf("expected project provenance after update: %s", w.Body.String())
	}

	// Restore returns provenance to "default".
	p = getProof()
	if w := post(url.Values{"form_proof": {p}, "action": {"restore"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on restore, got %d", w.Code)
	}
	r = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow/effective", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	w = httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `data-provenance="default"`) {
		t.Fatalf("expected default provenance after restore: %s", w.Body.String())
	}
}

// SR-373-0 criterion 6fce40ba-173c-4ca3-823b-e7cc21099f95.
func TestEffectiveWorkflowReadPostgres(t *testing.T) {
	db, srv, projID, mgrTok, repTok := setupWorkflowFixture(t)
	db.exec(t, `INSERT INTO workflow_policies (scope, transitions, update_threshold, resolve_threshold, close_threshold) VALUES ('', '{"new":["closed"]}', 25, 55, 70)`)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow/effective", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-provenance="site"`) {
		t.Fatalf("expected 200 site provenance, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Non-manager Reporter receives uniform 404.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/workflow/effective", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: repTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for non-manager on effective workflow, got %d", rec.Code)
	}
}
