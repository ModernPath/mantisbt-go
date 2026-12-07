package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/app"
	issuestore "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/reporting"
	reportingstore "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

func openIntegrationSearchTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MANTIS_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		t.Skip("MANTIS_TEST_DATABASE_URL / DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	migCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse migration dsn: %v", err)
	}
	migCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	migConn, err := pgx.ConnectConfig(ctx, migCfg)
	if err != nil {
		t.Fatalf("connect migration conn: %v", err)
	}

	migrationDir := filepath.Join("..", "..", "..", "migrations")
	entries, err := os.ReadDir(migrationDir)
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)

	if _, err := migConn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(migrationDir, name))
		if err != nil {
			t.Fatalf("read migration %s: %v", name, err)
		}
		if _, err := migConn.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	_ = migConn.Close(ctx)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func newIntegrationSearchReader(pool *pgxpool.Pool) *reportingstore.IntegrationSearchReader {
	projReader := projectstore.New(pool)
	issueReader := issuestore.NewIssueReader(pool, projReader, nil)
	access := app.QueueAccess(projReader, issueReader)
	provider := reportingstore.CompatibilityProvider{
		Config:       reporting.FilterConfig{Location: time.UTC},
		VisibleNotes: "public",
		TagDelimiter: ",",
	}
	return reportingstore.NewIntegrationSearch(pool, access, provider)
}

func TestIntegrationFilterListScopeAndThreshold(t *testing.T) {
	pool := openIntegrationSearchTestPool(t)
	ctx := context.Background()
	reader := newIntegrationSearchReader(pool)

	const (
		actorOwner  = "actor-owner"
		actorOther  = "actor-other"
		projectP    = "10000000-0000-4000-8000-000000000001"
		projectQ    = "10000000-0000-4000-8000-000000000002"
		filterPriv  = "20000000-0000-4000-8000-000000000001"
		filterPub   = "20000000-0000-4000-8000-000000000002"
		filterGlob  = "20000000-0000-4000-8000-000000000003"
		filterOther = "20000000-0000-4000-8000-000000000004"
		filterProjQ = "20000000-0000-4000-8000-000000000005"
	)

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'Project P', true, false), ($2::uuid, 'Project Q', true, false)`, []any{projectP, projectQ}},
		{`INSERT INTO project_actor_roles (actor_id, role_level) VALUES ($1, 25), ($2, 25)`, []any{actorOwner, actorOther}},
		{`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 25), ($1::uuid, $3, 25)`, []any{projectP, actorOwner, actorOther}},
		{`INSERT INTO workspace_named_filters (id, owner_id, scope, name, is_public, filter) VALUES
			($1::uuid, $3, $5, 'Alpha Mine', false, '{"version":1}'),
			($2::uuid, $4, $5, 'Beta Public', true, '{"version":1}'),
			($6::uuid, $4, '', 'Gamma Global', true, '{"version":1}'),
			($7::uuid, $4, $5, 'Hidden Other Private', false, '{"version":1}'),
			($8::uuid, $3, $9, 'Project Q Only', true, '{"version":1}')`, []any{filterPriv, filterPub, actorOwner, actorOther, projectP, filterGlob, filterOther, filterProjQ, projectQ}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed fixtures: %v", err)
		}
	}

	got, err := reader.ListIntegrationFilters(ctx, actorOwner, projectP)
	if err != nil {
		t.Fatalf("ListIntegrationFilters: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 filters, got %+v", got)
	}
	if got[0].ID != filterPriv || got[1].ID != filterPub || got[2].ID != filterGlob {
		t.Fatalf("unexpected order/filters: %+v", got)
	}

	// Raise project P's named_threshold above actorOwner's role (25 -> 55).
	if _, err := pool.Exec(ctx, `
		INSERT INTO workspace_filter_policies (scope, persistent_threshold, named_threshold, summary_threshold)
		VALUES ($1, 25, 55, 70)`, projectP); err != nil {
		t.Fatalf("raise named_threshold: %v", err)
	}
	below, err := reader.ListIntegrationFilters(ctx, actorOwner, projectP)
	if err != nil {
		t.Fatalf("ListIntegrationFilters below threshold: %v", err)
	}
	if len(below) != 0 {
		t.Fatalf("expected 0 filters below threshold, got %+v", below)
	}

	// Project Q is private without membership -> ErrUnavailable.
	if _, err := reader.ListIntegrationFilters(ctx, actorOwner, projectQ); !errors.Is(err, projects.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable for project Q, got %v", err)
	}
}

func TestIntegrationFilterSearchPagingAndFallback(t *testing.T) {
	pool := openIntegrationSearchTestPool(t)
	ctx := context.Background()
	reader := newIntegrationSearchReader(pool)

	const (
		actorOwner = "actor-owner"
		actorOther = "actor-other"
		projectP   = "10000000-0000-4000-8000-000000000011"
		categoryC  = "10000000-0000-4000-8000-000000000012"
		filterPub  = "20000000-0000-4000-8000-000000000011"
		filterArr  = "20000000-0000-4000-8000-000000000012"
		filterVer  = "20000000-0000-4000-8000-000000000013"
		filterPriv = "20000000-0000-4000-8000-000000000014"
		issue1     = "30000000-0000-4000-8000-000000000001"
		issue2     = "30000000-0000-4000-8000-000000000002"
		issue3     = "30000000-0000-4000-8000-000000000003"
	)

	def := reporting.FilterConfig{Location: time.UTC}.Defaults(false)
	def.Sticky = true
	def.Sort = []reporting.SortTerm{{Column: "last_updated", Ascending: false}}
	defBytes, err := json.Marshal(def)
	if err != nil {
		t.Fatalf("marshal default filter: %v", err)
	}

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'Project P', true, true)`, []any{projectP}},
		{`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'General', true)`, []any{categoryC, projectP}},
		{`INSERT INTO project_actor_roles (actor_id, role_level) VALUES ($1, 25), ($2, 25)`, []any{actorOwner, actorOther}},
		{`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 25), ($1::uuid, $3, 25)`, []any{projectP, actorOwner, actorOther}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			($1::uuid, $4::uuid, $5::uuid, $6, 'First public', 'd', '', '', 'new', 'open', 'public'),
			($2::uuid, $4::uuid, $5::uuid, $6, 'Hidden private', 'd', '', '', 'new', 'open', 'private'),
			($3::uuid, $4::uuid, $5::uuid, $6, 'Third public', 'd', '', '', 'new', 'open', 'public')`, []any{issue1, issue2, issue3, projectP, categoryC, actorOther}},
		{`INSERT INTO workspace_named_filters (id, owner_id, scope, name, is_public, filter) VALUES
			($1::uuid, $5, '', 'Global Public', true, $6::jsonb),
			($2::uuid, $5, $7, 'Bad Array', true, '[]'::jsonb),
			($3::uuid, $5, $7, 'Future Version', true, '{"version":2}'::jsonb),
			($4::uuid, $5, $7, 'Other Private', false, $6::jsonb)`, []any{filterPub, filterArr, filterVer, filterPriv, actorOther, string(defBytes), projectP}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed fixtures: %v", err)
		}
	}

	// Page 1 (perPage=1): should return issue1 and hasNext=true.
	p1, next1, err := reader.SearchIntegrationFilter(ctx, actorOwner, projectP, filterPub, 1, 1)
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(p1) != 1 || p1[0].ID != issue1 || !next1 {
		t.Fatalf("unexpected page 1: %+v next=%v", p1, next1)
	}

	// Page 2 (perPage=1): should return issue3 (issue2 is private) and hasNext=false.
	p2, next2, err := reader.SearchIntegrationFilter(ctx, actorOwner, projectP, filterPub, 2, 1)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	if len(p2) != 1 || p2[0].ID != issue3 || next2 {
		t.Fatalf("unexpected page 2: %+v next=%v", p2, next2)
	}

	// Page 3 (past end): empty slice, hasNext=false.
	p3, next3, err := reader.SearchIntegrationFilter(ctx, actorOwner, projectP, filterPub, 3, 1)
	if err != nil {
		t.Fatalf("page 3: %v", err)
	}
	if len(p3) != 0 || next3 {
		t.Fatalf("unexpected page 3: %+v next=%v", p3, next3)
	}

	// Unsupported stored data falls back to default filter and returns same items.
	for _, fallbackID := range []string{filterArr, filterVer} {
		items, hasNext, err := reader.SearchIntegrationFilter(ctx, actorOwner, projectP, fallbackID, 1, 50)
		if err != nil {
			t.Fatalf("fallback %s: %v", fallbackID, err)
		}
		if hasNext || len(items) != 2 || items[0].ID != issue1 || items[1].ID != issue3 {
			t.Fatalf("unexpected fallback %s result: %+v next=%v", fallbackID, items, hasNext)
		}
	}

	// Foreign private filter or missing filter returns ErrFilterUnavailable.
	for _, deniedID := range []string{filterPriv, "20000000-0000-4000-8000-000000000099"} {
		if _, _, err := reader.SearchIntegrationFilter(ctx, actorOwner, projectP, deniedID, 1, 50); !errors.Is(err, reporting.ErrFilterUnavailable) {
			t.Fatalf("expected ErrFilterUnavailable for %s, got %v", deniedID, err)
		}
	}
}
