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

// SR-370-0 criterion 31bd7706-eb0a-4e6e-91ac-bd7e85eaf485.
func TestProjectCategoriesVersionsFieldsPostgres(t *testing.T) {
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
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON project_categories, project_versions, custom_fields, project_custom_fields TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "admin-1", Username: "admin1", Verifier: string(hash), Enabled: true, SiteRole: identity.SiteRoleAdministrator},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjectAdmin(projectstore.NewGovernance(db.pool))
	srv.AttachProjectMetadata(projectstore.NewMetadata(db.pool))

	tok, ok, _ := sessions.Begin("admin1", testPassword, "")
	if !ok || !sessions.ConfirmRecentProof(tok, testPassword) {
		t.Fatal("admin1 login/confirm failed")
	}

	const projID = "11111111-1111-4111-8111-111111111111"
	const catInit = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES ($1, 'Meta Proj', true, true, 'new', 'open', 'public')`, projID)
	db.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1, $2, 'Initial', true)`, catInit, projID)
	db.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		VALUES ('99999999-1111-4111-8111-111111111111', $1, $2, 'admin-1', 'Issue 1', 'desc', '', '', 'new', 'open', 'public')`, projID, catInit)

	getProof := func(path string) string {
		r := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s failed: %d", path, w.Code)
		}
		return extractAdminFormProof(t, w.Body.String())
	}
	post := func(path string, vals url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+path, strings.NewReader(vals.Encode()))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w
	}

	// Category create + duplicate 422.
	p := getProof("/workspace/admin/projects/" + projID + "/categories")
	if w := post("/workspace/admin/projects/"+projID+"/categories", url.Values{"form_proof": {p}, "name": {"Backend"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on category create, got %d", w.Code)
	}
	p = getProof("/workspace/admin/projects/" + projID + "/categories")
	if w := post("/workspace/admin/projects/"+projID+"/categories", url.Values{"form_proof": {p}, "name": {"Backend"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on duplicate category, got %d", w.Code)
	}

	// Version create + duplicate 422.
	p = getProof("/workspace/admin/projects/" + projID + "/versions")
	if w := post("/workspace/admin/projects/"+projID+"/versions", url.Values{"form_proof": {p}, "name": {"v1.0"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on version create, got %d", w.Code)
	}
	p = getProof("/workspace/admin/projects/" + projID + "/versions")
	if w := post("/workspace/admin/projects/"+projID+"/versions", url.Values{"form_proof": {p}, "name": {"v1.0"}}); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on duplicate version, got %d", w.Code)
	}

	// Custom field create + incompatible type change & delete refused (409) when issue values exist; retire succeeds.
	p = getProof("/workspace/admin/projects/" + projID + "/fields")
	if w := post("/workspace/admin/projects/"+projID+"/fields", url.Values{"form_proof": {p}, "name": {"SeverityCode"}, "field_type": {"numeric"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on custom field create, got %d", w.Code)
	}
	var fieldID string
	if err := db.pool.QueryRow(context.Background(), `SELECT id::text FROM custom_fields WHERE name = 'SeverityCode'`).Scan(&fieldID); err != nil {
		t.Fatal(err)
	}
	db.exec(t, `INSERT INTO issue_custom_field_values (issue_id, field_id, field_value) VALUES ('99999999-1111-4111-8111-111111111111', $1, '42')`, fieldID)
	p = getProof("/workspace/admin/projects/" + projID + "/fields")
	if w := post("/workspace/admin/projects/"+projID+"/fields", url.Values{"form_proof": {p}, "action": {"update_type"}, "field_id": {fieldID}, "field_type": {"enum"}}); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on incompatible type change with stored values, got %d", w.Code)
	}
	p = getProof("/workspace/admin/projects/" + projID + "/fields")
	if w := post("/workspace/admin/projects/"+projID+"/fields", url.Values{"form_proof": {p}, "action": {"delete"}, "field_id": {fieldID}}); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on delete with stored values, got %d", w.Code)
	}
	p = getProof("/workspace/admin/projects/" + projID + "/fields")
	if w := post("/workspace/admin/projects/"+projID+"/fields", url.Values{"form_proof": {p}, "action": {"retire"}, "field_id": {fieldID}}); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 on custom field retire, got %d", w.Code)
	}
}
