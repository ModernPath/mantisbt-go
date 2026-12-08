package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/migrations"
)

func appTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("MANTIS_PILOT_PG_DSN unset")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	schema := fmt.Sprintf("app_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); err != nil {
		admin.Close()
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		admin.Close()
	})
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET search_path TO "+pgx.Identifier{schema}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool config: %v", err)
	}
	t.Cleanup(pool.Close)
	pkg, err := migrations.Load()
	if err != nil {
		t.Fatalf("migrations.Load: %v", err)
	}
	for _, step := range pkg.Steps {
		if _, err := pool.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply %s: %v", step.Name, err)
		}
	}
	return pool
}

func TestProjectLifecycleFieldsValidationPostgres(t *testing.T) {
	ctx := context.Background()
	pool := appTestPool(t)

	const (
		projID = "10030000-0000-4000-8000-000000000001"
		catID  = "10030000-0000-4000-8000-000000000002"
		issID  = "10030000-0000-4000-8000-000000000003"
	)
	for _, stmt := range []string{
		`DELETE FROM issue_lifecycle_field_values WHERE issue_id='` + issID + `'`,
		`DELETE FROM project_lifecycle_field_definitions WHERE project_id='` + projID + `'`,
		`DELETE FROM project_lifecycle_field_policies WHERE project_id='` + projID + `'`,
		`DELETE FROM issues WHERE id='` + issID + `'`,
		`DELETE FROM project_members WHERE project_id='` + projID + `'`,
		`DELETE FROM project_categories WHERE id='` + catID + `'`,
		`DELETE FROM projects WHERE id='` + projID + `'`,
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'Proj1003', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projID + `', 'bob', 55)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + projID + `', '` + catID + `', 'bob', 'Iss1003', 'd', '', '', 'new', 'open', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed 1003: %v", err)
		}
	}

	policies := IssueMovePolicies{Reader: projectstore.New(pool)}

	// 1. Missing or unverified project policy returns LifecycleFieldsUnverified (fail-closed); verified empty policy allows Resolve.
	dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve)
	if err != nil || dec != projects.LifecycleFieldsUnverified {
		t.Fatalf("missing policy Resolve = %v, err=%v", dec, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project_lifecycle_field_policies (project_id, policy_verified) VALUES ($1::uuid, false)`, projID); err != nil {
		t.Fatalf("insert unverified policy: %v", err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve); err != nil || dec != projects.LifecycleFieldsUnverified {
		t.Fatalf("unverified empty policy Resolve = %v, err=%v", dec, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE project_lifecycle_field_policies SET policy_verified=true WHERE project_id=$1::uuid`, projID); err != nil {
		t.Fatalf("verify policy: %v", err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve); err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("verified empty policy Resolve = %v, err=%v", dec, err)
	}

	// 2. Add required string, integer, enum fields; missing values deny Resolve.
	for _, stmt := range []string{
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve, min_length, max_length) VALUES ('` + projID + `', 'root_cause', 'Root Cause', 'string', true, 3, 20)`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve) VALUES ('` + projID + `', 'pr_num', 'PR #', 'integer', true)`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_close, enum_options) VALUES ('` + projID + `', 'qa_signoff', 'QA Signoff', 'enum', true, '["pass","waived"]')`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type) VALUES ('` + projID + `', 'notes', 'Notes', 'string')`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, write_threshold) VALUES ('` + projID + `', 'mgr_note', 'Manager Note', 'string', 70)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("insert field defs: %v", err)
		}
	}
	dec, err = policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve)
	if err != nil || dec != projects.LifecycleFieldsDenied {
		t.Fatalf("missing required Resolve = %v, err=%v", dec, err)
	}

	// 3. Invalid integer / string / enum, 64-field limit, and WriteThreshold rejected by SaveIssueLifecycleFieldValues.
	for _, tc := range []struct {
		name    string
		values  map[string]string
		wantErr error
	}{
		{"non-canonical integer", map[string]string{"pr_num": "01"}, projects.ErrLifecycleFieldInvalid},
		{"padded integer", map[string]string{"pr_num": " 42 "}, projects.ErrLifecycleFieldInvalid},
		{"padded enum", map[string]string{"qa_signoff": " pass "}, projects.ErrLifecycleFieldInvalid},
		{"string > 255 runes", map[string]string{"notes": strings.Repeat("a", 256)}, projects.ErrLifecycleFieldInvalid},
		{"string > 1020 bytes", map[string]string{"notes": strings.Repeat("😀", 256)}, projects.ErrLifecycleFieldInvalid},
		{"below write_threshold", map[string]string{"mgr_note": "restricted"}, issues.ErrLifecycleFields},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx (%s): %v", tc.name, err)
		}
		if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, tc.values); !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.wantErr, err)
		}
		_ = tx.Rollback(ctx)
	}
	tooMany := make(map[string]string, 65)
	for i := 0; i < 65; i++ {
		tooMany[fmt.Sprintf("k%02d", i)] = "v"
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx (>64 fields): %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, tooMany); !errors.Is(err, projects.ErrLifecycleFieldInvalid) {
		t.Fatalf(">64 fields: expected ErrLifecycleFieldInvalid, got %v", err)
	}
	_ = tx.Rollback(ctx)

	// 4. Valid values (including 255-rune / 1020-byte boundary) save and pass Resolve & Close checks.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, map[string]string{
		"root_cause": "race-fix",
		"pr_num":     "42",
		"qa_signoff": "pass",
		"notes":      strings.Repeat("😀", 255),
	}); err != nil {
		t.Fatalf("SaveIssueLifecycleFieldValues: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve); err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("valid Resolve = %v, err=%v", dec, err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsClose); err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("valid Close = %v, err=%v", dec, err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx (optional empty string): %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, map[string]string{
		"notes": "",
	}); err != nil {
		t.Fatalf("SaveIssueLifecycleFieldValues optional empty string: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit (optional empty string): %v", err)
	}

	// 5. Unverified policy yields LifecycleFieldsUnverified.
	if _, err := pool.Exec(ctx, `UPDATE project_lifecycle_field_definitions SET policy_verified=false WHERE project_id=$1::uuid AND field_key='pr_num'`, projID); err != nil {
		t.Fatalf("unverify: %v", err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve); err != nil || dec != projects.LifecycleFieldsUnverified {
		t.Fatalf("unverified Resolve = %v, err=%v", dec, err)
	}
}

func TestProjectLifecycleFieldsLegacySyncAndLimitPostgres(t *testing.T) {
	ctx := context.Background()
	pool := appTestPool(t)

	const (
		projID = "10030000-0000-4000-8000-000000000101"
		catID  = "10030000-0000-4000-8000-000000000102"
		issID  = "10030000-0000-4000-8000-000000000103"
	)
	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'Proj1003Legacy', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projID + `', 'bob', 55)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + projID + `', '` + catID + `', 'bob', 'Iss1003Legacy', 'd', '', '', 'new', 'open', 'public')`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve, legacy_field_id) VALUES ('` + projID + `', 'legacy_sync', 'Legacy Sync', 'string', true, 701)`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type) VALUES ('` + projID + `', 'plain_field', 'Plain Field', 'string')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed legacy sync: %v", err)
		}
	}

	policies := IssueMovePolicies{Reader: projectstore.New(pool)}

	// 1. SaveIssueLifecycleFieldValues syncs legacy_field_id definitions to issue_custom_filter_values on insert and update.
	for _, want := range []string{"initial", "updated"} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx (%s): %v", want, err)
		}
		if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, map[string]string{
			"legacy_sync": want,
			"plain_field": "ignored-by-reporting",
		}); err != nil {
			t.Fatalf("SaveIssueLifecycleFieldValues (%s): %v", want, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit (%s): %v", want, err)
		}
		var got string
		if err := pool.QueryRow(ctx, `SELECT value FROM issue_custom_filter_values WHERE issue_id=$1::uuid AND legacy_field_id=701`, issID).Scan(&got); err != nil {
			t.Fatalf("query issue_custom_filter_values (%s): %v", want, err)
		}
		if got != want {
			t.Fatalf("issue_custom_filter_values.value = %q, want %q", got, want)
		}
		var count int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_custom_filter_values WHERE issue_id=$1::uuid`, issID).Scan(&count); err != nil {
			t.Fatalf("count issue_custom_filter_values: %v", err)
		}
		if count != 1 {
			t.Fatalf("issue_custom_filter_values count = %d, want 1", count)
		}
		var fieldKind string
		var readThreshold int
		if err := pool.QueryRow(ctx, `SELECT kind, read_threshold FROM issue_custom_filter_fields WHERE project_id=$1::uuid AND legacy_field_id=701`, projID).Scan(&fieldKind, &readThreshold); err != nil {
			t.Fatalf("query issue_custom_filter_fields (%s): %v", want, err)
		}
		if fieldKind != "text" || readThreshold != 10 {
			t.Fatalf("issue_custom_filter_fields = (%q, %d), want (\"text\", 10)", fieldKind, readThreshold)
		}
	}

	// 2. Up to 64 active definitions are allowed (exercising FOR SHARE inside a tx); > 64 active definitions yield LifecycleFieldsUnverified.
	if _, err := pool.Exec(ctx, `INSERT INTO project_lifecycle_field_policies (project_id, policy_verified) VALUES ($1::uuid, true)`, projID); err != nil {
		t.Fatalf("verify policy: %v", err)
	}
	for i := 2; i < 64; i++ {
		key := fmt.Sprintf("extra_%02d", i)
		if _, err := pool.Exec(ctx, `INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type) VALUES ($1::uuid, $2, $2, 'string')`, projID, key); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin check tx (64 defs): %v", err)
	}
	dec, err := policies.CheckLifecycleFields(ctx, tx, "bob", projID, issID, projects.LifecycleFieldsResolve)
	_ = tx.Rollback(ctx)
	if err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("64 active defs Resolve = %v, err=%v", dec, err)
	}

	if _, err := pool.Exec(ctx, `INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type) VALUES ($1::uuid, 'extra_64', 'extra_64', 'string')`, projID); err != nil {
		t.Fatalf("insert extra_64: %v", err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin check tx (65 defs): %v", err)
	}
	dec, err = policies.CheckLifecycleFields(ctx, tx, "bob", projID, issID, projects.LifecycleFieldsResolve)
	_ = tx.Rollback(ctx)
	if err != nil || dec != projects.LifecycleFieldsUnverified {
		t.Fatalf("65 active defs Resolve = %v, err=%v", dec, err)
	}

	if _, err := pool.Exec(ctx, `UPDATE project_lifecycle_field_definitions SET retired_at=current_timestamp WHERE project_id=$1::uuid AND field_key='extra_64'`, projID); err != nil {
		t.Fatalf("retire extra_64: %v", err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin check tx (64 active + 1 retired): %v", err)
	}
	dec, err = policies.CheckLifecycleFields(ctx, tx, "bob", projID, issID, projects.LifecycleFieldsResolve)
	_ = tx.Rollback(ctx)
	if err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("64 active + 1 retired Resolve = %v, err=%v", dec, err)
	}
}
