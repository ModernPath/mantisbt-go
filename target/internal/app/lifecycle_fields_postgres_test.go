package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/migrations"
)

func TestProjectLifecycleFieldsValidationPostgres(t *testing.T) {
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("MANTIS_PILOT_PG_DSN unset")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	defer pool.Close()
	pkg, err := migrations.Load()
	if err != nil {
		t.Fatalf("migrations.Load: %v", err)
	}
	for _, step := range pkg.Steps {
		if _, err := pool.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply %s: %v", step.Name, err)
		}
	}

	const (
		projID = "10030000-0000-4000-8000-000000000001"
		catID  = "10030000-0000-4000-8000-000000000002"
		issID  = "10030000-0000-4000-8000-000000000003"
	)
	for _, stmt := range []string{
		`DELETE FROM issue_lifecycle_field_values WHERE issue_id='` + issID + `'`,
		`DELETE FROM project_lifecycle_field_definitions WHERE project_id='` + projID + `'`,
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

	// 1. Verified empty policy allows Resolve and Close.
	dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve)
	if err != nil || dec != projects.LifecycleFieldsAllowed {
		t.Fatalf("empty policy Resolve = %v, err=%v", dec, err)
	}

	// 2. Add required string, integer, enum fields; missing values deny Resolve.
	for _, stmt := range []string{
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve, min_length, max_length) VALUES ('` + projID + `', 'root_cause', 'Root Cause', 'string', true, 3, 20)`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve) VALUES ('` + projID + `', 'pr_num', 'PR #', 'integer', true)`,
		`INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_close, enum_options) VALUES ('` + projID + `', 'qa_signoff', 'QA Signoff', 'enum', true, '["pass","waived"]')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("insert field defs: %v", err)
		}
	}
	dec, err = policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve)
	if err != nil || dec != projects.LifecycleFieldsDenied {
		t.Fatalf("missing required Resolve = %v, err=%v", dec, err)
	}

	// 3. Invalid integer / string / enum rejected by SaveIssueLifecycleFieldValues.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, map[string]string{"pr_num": "01"}); !errors.Is(err, projects.ErrLifecycleFieldInvalid) {
		t.Fatalf("expected ErrLifecycleFieldInvalid for non-canonical integer, got %v", err)
	}
	_ = tx.Rollback(ctx)

	// 4. Valid values save and pass Resolve & Close checks.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", projID, issID, map[string]string{
		"root_cause": "race-fix",
		"pr_num":     "42",
		"qa_signoff": "pass",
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

	// 5. Unverified policy yields LifecycleFieldsUnverified.
	if _, err := pool.Exec(ctx, `UPDATE project_lifecycle_field_definitions SET policy_verified=false WHERE project_id=$1::uuid AND field_key='pr_num'`, projID); err != nil {
		t.Fatalf("unverify: %v", err)
	}
	if dec, err := policies.CheckLifecycleFields(ctx, pool, "bob", projID, issID, projects.LifecycleFieldsResolve); err != nil || dec != projects.LifecycleFieldsUnverified {
		t.Fatalf("unverified Resolve = %v, err=%v", dec, err)
	}
}
