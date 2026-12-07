package web

import (
	"context"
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

// SR-360-0 criterion dc1d1f70-1c99-44c7-af1e-93fcf1a9c221; TestCase f4c7c826-d0e7-4d86-98a5-f363e8d4a47e.
func TestSummaryDrillThroughPostgres(t *testing.T) {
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
		{ID: "mgr-1", Username: "mgr1", Verifier: string(hash), Enabled: true},
		{ID: "rep-1", Username: "rep1", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	const (
		projA = "11111111-1111-4111-8111-111111111111"
		catA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	)
	db.exec(t, `INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES ($1, 'Summary Alpha', true, true, 'new', 'open', 'public')`, projA)
	db.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1, $2, 'General', true)`, catA, projA)
	db.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, 'mgr-1', 70), ($1, 'rep-1', 25)`, projA)
	db.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		VALUES ('99999999-1111-4111-8111-111111111111', $1, $2, 'mgr-1', 'Sum 1', 'desc', '', '', 'new', 'open', 'public')`, projA, catA)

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

	mgrTok, ok, _ := sessions.Begin("mgr1", testPassword, "")
	if !ok {
		t.Fatal("mgr1 login failed")
	}
	repTok, ok, _ := sessions.Begin("rep1", testPassword, "")
	if !ok {
		t.Fatal("rep1 login failed")
	}

	// Reporter is refused summary (403).
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/reports/summary?project="+projA, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: repTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reporter summary, got %d", rec.Code)
	}

	// Manager receives status, project drill-through link, and category breakdown.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/reports/summary?project="+projA, nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: mgrTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for manager summary, got %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/workspace?project=`+projA+`"`) || !strings.Contains(body, `data-summary-category="General"`) {
		t.Fatalf("missing project drill-through link or category breakdown: %s", body)
	}
}
