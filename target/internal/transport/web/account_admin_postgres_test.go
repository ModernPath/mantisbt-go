package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// SR-371-0 criterion 20706bb7-6fcb-44de-bf03-9f61dbd13163.
func TestAccountAdministrationPostgres(t *testing.T) {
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
	db.exec(t, `INSERT INTO site_roles (actor_id, site_role) VALUES ('durable-admin', 'site_administrator')`)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "durable-admin", Username: "dadmin", DisplayName: "Durable Admin", Verifier: string(hash), Enabled: true},
		{ID: "regular-1", Username: "reg1", DisplayName: "Regular User", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	membership := projectstore.NewMembership(db.pool, nil)
	srv.AttachProjectMembership(membership)
	srv.AttachSiteRoleReader(membership)

	login := func(u string) string {
		tok, ok, _ := sessions.Begin(u, testPassword, "")
		if !ok || !sessions.ConfirmRecentProof(tok, testPassword) {
			t.Fatalf("login/confirm %s failed", u)
		}
		return tok
	}
	adminTok := login("dadmin")
	regTok := login("reg1")

	// Durable site_administrator can search/list and view account detail.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/accounts?q=reg1", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "reg1") {
		t.Fatalf("expected 200 account index with reg1, got %d (%s)", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/accounts/regular-1", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: adminTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Regular User") {
		t.Fatalf("expected 200 account detail, got %d", rec.Code)
	}

	// Non-admin receives 404.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/admin/accounts", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: regTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for non-admin account access, got %d", rec.Code)
	}
}
