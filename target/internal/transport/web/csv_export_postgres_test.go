package web

import (
	"context"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// SR-361-0 criterion 73ded70c-015d-4c22-85e8-4b164361133f; TestCase 3a6d807f-5211-4a68-840f-f3527a13f932.
func TestCSVExportPostgres(t *testing.T) {
	db := openReportingDB(t)
	for _, mig := range []string{"0005_queue_presentation.sql", "0006_filter_compatibility.sql", "0007_project_status.sql", "0008_named_views.sql", "0009_project_membership_governance.sql", "0010_csv_export_policy.sql"} {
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
		{ID: "dev-1", Username: "dev1", Verifier: string(hash), Enabled: true},
		{ID: "rep-1", Username: "rep1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		projPub  = "11111111-1111-4111-8111-111111111111"
		projPriv = "22222222-2222-4222-8222-222222222222"
		catPub   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		catPriv  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES
		($1, 'CSV Public', true, true, 'new', 'open', 'public'),
		($2, 'CSV Private', true, false, 'new', 'open', 'private')`, projPub, projPriv)
	db.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1, $2, 'General', true), ($3, $4, 'Secret', true)`, catPub, projPub, catPriv, projPriv)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, 'dev-1', 55), ($1, 'rep-1', 25)`, projPub)
	// Require Developer (55) for CSV export while Reporter (25) can still read.
	db.exec(t, `INSERT INTO workspace_filter_policies (scope, export_threshold) VALUES ($1, 55)`, projPub)

	// Seed 501 public issues (first has formula-leading + quoted multiline text) + 1 inaccessible private issue.
	db.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		SELECT ('95000000-0000-4000-8000-' || lpad(i::text, 12, '0'))::uuid, $1, $2, 'dev-1',
			CASE WHEN i = 1 THEN '=SUM(A1), "Éclair"' || E'\nline2' ELSE 'Export row ' || i END,
			'desc', '', '', 'new', 'open', 'public'
		FROM generate_series(1, 501) AS g(i)`, projPub, catPub)
	db.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		VALUES ('96000000-0000-4000-8000-000000000001', $1, $2, 'other', 'Hidden Private Issue', 'desc', '', '', 'new', 'open', 'private')`, projPriv, catPriv)

	reader := projectstore.New(db.pool)
	store := queuestore.FilterStore{
		Pool: db.pool,
		AuthorizeProject: func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
			return reader.LookupIn(ctx, tx, actor, scope)
		},
	}
	cfg, provider := app.PilotCompatibility(20, false)
	issueReader := issuepostgres.NewIssueReader(db.pool, reader, app.IssueProfiles{Identity: sessions})
	queue := queuestore.NewQueue(db.pool, app.QueueAccess(reader, issueReader), provider)
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachProjects(reader)
	srv.AttachQueue(queue)
	if err := srv.AttachCompatibilityFilters(cfg, store, queue); err != nil {
		t.Fatal(err)
	}

	devTok, ok, _ := sessions.Begin("dev1", testPassword, "")
	if !ok {
		t.Fatal("dev1 login failed")
	}
	repTok, ok, _ := sessions.Begin("rep1", testPassword, "")
	if !ok {
		t.Fatal("rep1 login failed")
	}

	// Reporter is refused export (403).
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/exports/issues.csv?project="+projPub, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: repTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reporter export, got %d", rec.Code)
	}

	// Developer exports all 501 permitted rows across 500-row batches with formula escaping and quoting.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/exports/issues.csv?project="+projPub, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: devTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("expected 200 text/csv, got %d (%s)", rec.Code, rec.Header().Get("Content-Type"))
	}
	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("csv parse failed: %v", err)
	}
	if len(records) != 502 { // 1 header + 501 rows
		t.Fatalf("expected 502 CSV records (header + 501 rows), got %d", len(records))
	}
	if strings.Contains(rec.Body.String(), "Hidden Private Issue") {
		t.Fatal("leaked inaccessible private issue into CSV")
	}
	var sawEscaped bool
	for _, r := range records[1:] {
		if strings.HasPrefix(r[2], "'=SUM(A1)") {
			sawEscaped = true
			break
		}
	}
	if !sawEscaped {
		t.Fatal("expected formula-leading summary to be escaped with leading quote")
	}

	// Zero-match export returns 200 text/csv header-only.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/exports/issues.csv?project="+projPub+"&search=no-such-match-xyz", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: devTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 header-only on zero matches, got %d", rec.Code)
	}
	emptyRecords, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil || len(emptyRecords) != 1 {
		t.Fatalf("expected 1 header record on zero matches, got %d (err=%v)", len(emptyRecords), err)
	}
}
