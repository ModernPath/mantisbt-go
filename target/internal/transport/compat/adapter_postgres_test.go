package compat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	identitystore "mantisbtmodern.local/pilot/internal/identity/postgres"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	queuestore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

// SR-396-0 criterion e29062b1-7c0f-4f21-b065-fe94b7ee3378.
func TestCompatAdapterPostgres(t *testing.T) {
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("set MANTIS_PILOT_PG_DSN to an isolated PostgreSQL 16 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	schema := "compat_pg_" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	role := schema + "_app"
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema+"; CREATE ROLE "+role+" NOLOGIN; SET search_path TO "+schema, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE; DROP ROLE IF EXISTS "+role)
	})

	migs, err := filepath.Glob("../../../migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(migs)
	for _, m := range migs {
		b, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, string(b)); err != nil {
			t.Fatalf("migration %s: %v", m, err)
		}
	}
	if _, err := admin.Exec(ctx,
		"GRANT USAGE ON SCHEMA "+schema+" TO "+role+
			"; GRANT SELECT ON ALL TABLES IN SCHEMA "+schema+" TO "+role+
			"; GRANT INSERT, UPDATE, DELETE ON api_tokens, issues, issue_history, issue_submission_receipts TO "+role+
			"; GRANT USAGE ON ALL SEQUENCES IN SCHEMA "+schema+" TO "+role,
		pgx.QueryExecModeSimpleProtocol,
	); err != nil {
		t.Fatal(err)
	}

	projID := "11111111-1111-4111-8111-111111111111"
	catID := "22222222-2222-4222-8222-222222222222"
	if _, err := admin.Exec(ctx,
		`INSERT INTO projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility) VALUES ($1, 'Compat Alpha', true, false, 'new', 'open', 'public');
		 INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($2, $1, 'General', true);
		 INSERT INTO project_members (project_id, actor_id) VALUES ($1, 'actor-1')`,
		pgx.QueryExecModeSimpleProtocol, projID, catID,
	); err != nil {
		t.Fatal(err)
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	sessions, err := identity.New([]identity.Account{
		{ID: "actor-1", Username: "u1", DisplayName: "User One", Verifier: "$2a$12$abcdefghijklmnopqrstuuABCDEFGHIJKLMNOPQRSTUVWXYZ01234", Enabled: true},
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	reader := projectstore.New(pool)
	tokenSvc := identity.NewTokenService(sessions, identitystore.NewTokenStore(pool), app.TokenProjects{Reader: reader}, nil)
	issued, err := tokenSvc.Create(ctx, identity.CreateRequest{
		Owner:      "actor-1",
		Name:       "compat-sync",
		Projects:   []string{projID},
		Operations: []string{string(identity.OperationIssueRead), string(identity.OperationIssueReport)},
	})
	if err != nil {
		t.Fatal(err)
	}

	issueReader := issuepostgres.NewIssueReader(pool, reader, app.IssueProfiles{Identity: sessions})
	reportingSvc := issues.NewReporting(app.ReportingProjects{Reader: reader}, issuepostgres.New(pool))
	_, compatProv := app.PilotCompatibility(20, false)
	queue := queuestore.NewQueue(pool, app.QueueAccess(reader, issueReader), compatProv)

	srv := New(tokenSvc, app.TokenScope{Projects: reader}, issueReader, reportingSvc, queue, "pilot.local", Config{
		Enabled:   true,
		Consumers: map[string]time.Time{"legacy-sync": time.Now().Add(time.Hour)},
	}, time.Now)

	// 1. Create issue via REST compatibility adapter.
	body := `{"summary":"PG Compat Issue","description":"via rest adapter","project":{"id":"` + projID + `"},"category":{"id":"` + catID + `"}}`
	req := httptest.NewRequest(http.MethodPost, "https://pilot.local/api/rest/issues", strings.NewReader(body))
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer "+issued.Value)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), "PG Compat Issue") {
		t.Fatalf("expected 201 created via REST compat adapter, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. Read issue list via REST compatibility adapter.
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues?project_id="+projID, nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer "+issued.Value)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "PG Compat Issue") {
		t.Fatalf("expected 200 list with PG Compat Issue, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Revoke token -> subsequent call fails with 401.
	if _, err := tokenSvc.Revoke(ctx, "actor-1", issued.Token.ID); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "https://pilot.local/api/rest/issues?project_id="+projID, nil)
	req.Header.Set("X-Mantis-Consumer", "legacy-sync")
	req.Header.Set("Authorization", "Bearer "+issued.Value)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revocation, got %d", rec.Code)
	}
	_ = projects.ErrUnavailable
}
