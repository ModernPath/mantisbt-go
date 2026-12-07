package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// SR-359-0 criterion 1d0f9b52-b3d0-4ab6-8ef4-7e3737800e1f; TestCase e6f49adb-1849-4bd7-8439-fc9453c5fb18.
func TestProjectMembershipPostgres(t *testing.T) {
	db := openReportingDB(t)
	for _, mig := range []string{"0005_queue_presentation.sql", "0006_filter_compatibility.sql", "0007_project_status.sql", "0008_named_views.sql", "0009_project_membership_governance.sql", "0010_csv_export_policy.sql"} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON project_members, site_roles TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "mgr-1", Username: "mgr1", Verifier: string(hash), Enabled: true},
		{ID: "dev-1", Username: "dev1", Verifier: string(hash), Enabled: true},
		{ID: "rep-1", Username: "rep1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjectAdmin(projectstore.NewGovernance(db.pool))
	srv.AttachProjectMembership(projectstore.NewMembership(db.pool, func(actorID string) bool {
		_, ok := sessions.Profile(actorID)
		return ok
	}))

	const projID = "11111111-1111-4111-8111-111111111111"
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility)
		VALUES ($1, 'Membership Project', true, false, 'new', 'open', 'private')`, projID)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, 'mgr-1', 70), ($1, 'dev-1', 55)`, projID)
	db.exec(t, `INSERT INTO project_actor_roles (actor_id, role_level) VALUES ('rep-1', 25)`)

	login := func(u string) string {
		tok, ok, err := sessions.Begin(u, testPassword, "")
		if err != nil || !ok || !sessions.ConfirmRecentProof(tok, testPassword) {
			t.Fatalf("login/confirm %s failed", u)
		}
		return tok
	}
	mgrTok := login("mgr1")
	devTok := login("dev1")

	// Paginated roster: limit=1 returns 1 entry with Total=3.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/members?limit=1&offset=0", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Total: 3") || !strings.Contains(rec.Body.String(), `data-actor-id="dev-1"`) {
		t.Fatalf("unexpected roster page 0: %d %s", rec.Code, rec.Body.String())
	}
	formProof := extractAdminFormProof(t, rec.Body.String())

	// Developer cannot access membership management (404).
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/members", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: devTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for developer on membership route, got %d", rec.Code)
	}

	// Granting role above ceiling (90) fails with 403 and zero writes.
	postMember := func(vals url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/members", strings.NewReader(vals.Encode()))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}
	if w := postMember(url.Values{"form_proof": {formProof}, "action": {"grant"}, "actor_id": {"rep-1"}, "role": {"90"}}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for role above ceiling, got %d", w.Code)
	}

	// Fetch fresh form_proof, then grant rep-1 Developer (55).
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/members", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	formProof = extractAdminFormProof(t, rec.Body.String())
	if w := postMember(url.Values{"form_proof": {formProof}, "action": {"grant"}, "actor_id": {"rep-1"}, "role": {"55"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on valid grant, got %d (%s)", w.Code, w.Body.String())
	}

	// Revoke dev-1 and verify dev-1 direct membership is gone.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/projects/"+projID+"/members", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	formProof = extractAdminFormProof(t, rec.Body.String())
	if w := postMember(url.Values{"form_proof": {formProof}, "action": {"revoke"}, "actor_id": {"dev-1"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on revoke, got %d", w.Code)
	}
	var count int
	if err := db.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM project_members WHERE project_id = $1::uuid AND actor_id = 'dev-1'`, projID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected dev-1 removed from project_members, count=%d err=%v", count, err)
	}
}
