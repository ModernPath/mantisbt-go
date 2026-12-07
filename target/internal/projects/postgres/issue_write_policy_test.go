package postgres

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"mantisbtmodern.local/pilot/internal/projects"

	"mantisbtmodern.local/pilot/migrations"
)

const policyProject = "9f420000-0000-4000-8000-000000000001"

func openIssuePolicyFixture(t *testing.T) (*pgx.Conn, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("set MANTIS_PILOT_PG_DSN for the PostgreSQL policy fixture")
	}
	ctx := context.Background()
	operator, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operator.Close(ctx) })
	var schema string
	if err := operator.QueryRow(ctx, `SELECT 'issue_policy_' || substr(replace(gen_random_uuid()::text,'-',''),1,12)`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	if _, err := operator.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := operator.Exec(ctx, "DROP SCHEMA "+quotedSchema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := operator.Exec(ctx, "SET search_path TO "+quotedSchema); err != nil {
		t.Fatal(err)
	}
	pkg, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range pkg.Steps {
		if _, err := operator.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply %s: %v", step.Name, err)
		}
		if step.Version == 13 {
			if _, err := operator.Exec(ctx, `INSERT INTO projects(id,name,enabled,is_public) VALUES ($1,'Workflow project',true,true)`, policyProject); err != nil {
				t.Fatal(err)
			}
		}
	}
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.Close(ctx) })
	if _, err := observer.Exec(ctx, "SET search_path TO "+quotedSchema); err != nil {
		t.Fatal(err)
	}
	return operator, observer
}

// SR-352 and SR-353: override writes contend with the project guard used by issue actions.
func TestIssueWritePolicyMigrationProvidesDefaultsAndGuard(t *testing.T) {
	operator, observer := openIssuePolicyFixture(t)
	ctx := context.Background()
	tx, err := operator.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var update, handle int
	if err := tx.QueryRow(ctx, `INSERT INTO project_issue_write_policies(project_id)
		VALUES ($1) RETURNING update_threshold,handle_threshold`, policyProject).Scan(&update, &handle); err != nil {
		t.Fatalf("installing an owning project policy: %v", err)
	}
	if update != 40 || handle != 55 {
		t.Fatalf("unexpected legacy policy defaults: update=%d handle=%d", update, handle)
	}
	var acquired bool
	if err := observer.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(
		issue_attachment_authorization_key(current_schema(), 'project', $1))`, policyProject).Scan(&acquired); err != nil {
		t.Fatal(err)
	}
	if acquired {
		t.Fatal("an in-flight project policy write left the issue write guard available")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err = observer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(
		issue_attachment_authorization_key(current_schema(), 'project', $1))`, policyProject); err != nil {
		t.Fatal(err)
	}
	if _, err := operator.Exec(ctx, `SET lock_timeout = '100ms'`); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{
		`UPDATE project_issue_write_policies SET handle_threshold=70 WHERE project_id=$1`,
		`DELETE FROM project_issue_write_policies WHERE project_id=$1`,
	} {
		_, err := operator.Exec(ctx, mutation, policyProject)
		var postgresErr *pgconn.PgError
		if !errors.As(err, &postgresErr) || postgresErr.Code != "55P03" {
			t.Fatalf("policy mutation did not wait for the active issue write guard: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := operator.Exec(ctx, `DELETE FROM project_issue_write_policies WHERE project_id=$1`, policyProject); err != nil {
		t.Fatalf("policy deletion after release: %v", err)
	}
}

// SR-352 and SR-353: workflow defaults and overrides are resolved in the guarded transaction.
// This supporting test covers the Projects half of A2 and A3. The traceable acceptance also needs the real issue command.
func TestIssueWritePolicyEffectiveOverrides(t *testing.T) {
	operator, observer := openIssuePolicyFixture(t)
	ctx := context.Background()
	reader := New(nil)
	policy, err := reader.IssueWritePolicy(ctx, observer, policyProject)
	if err != nil {
		t.Fatal(err)
	}
	assert := func(ok bool, message string) {
		t.Helper()
		if !ok {
			t.Fatal(message)
		}
	}
	assert(policy.UpdateThreshold == projects.Updater && policy.AssignThreshold == projects.Developer &&
		policy.HandleThreshold == projects.Developer && policy.ReadOnlyOverride == projects.Manager, "incorrect fallback role thresholds")
	assert(policy.AutoAssign && policy.AssignedStatus == 50 && policy.ReadOnlyStatus == 80, "incorrect fallback write rules")
	assert(policy.AllowsTransition(10, 50) && !policy.AllowsTransition(10, 999), "incorrect fallback transition")
	assert(policy.AllowsPriority(10) && policy.AllowsPriority(60) && !policy.AllowsPriority(99), "incorrect fallback priorities")
	assert(policy.Lifecycle.SubmitStatus == 10 && policy.Lifecycle.ReopenStatus == 20 &&
		policy.Lifecycle.ResolvedStatus == 80 && policy.Lifecycle.ClosedStatus == 90 &&
		!policy.Lifecycle.AllowReporterClose && policy.Lifecycle.AllowReporterReopen && !policy.Lifecycle.AllowUnresolvedChildren,
		"incorrect fallback lifecycle rules")
	if _, err := operator.Exec(ctx, `INSERT INTO project_issue_write_policies
		(project_id,handle_threshold,priorities,workflow,lifecycle)
		VALUES ($1,70,ARRAY[10,50],' {"10":[],"20":[50]} ',
		'{"allow_reporter_close":true,"target_status_thresholds":{"50":70}}')`, policyProject); err != nil {
		t.Fatal(err)
	}
	policy, err = reader.IssueWritePolicy(ctx, observer, policyProject)
	if err != nil {
		t.Fatal(err)
	}
	assert(policy.AssignThreshold == projects.Manager && policy.HandleThreshold == projects.Manager, "unset assignment role did not inherit handle role")
	assert(!policy.AllowsTransition(10, 50) && policy.AllowsTransition(20, 50) &&
		!policy.AllowsTransition(20, 80) && policy.AllowsTransition(30, 50), "missing, empty and restricted workflow rows are indistinguishable")
	assert(policy.AllowsPriority(50) && !policy.AllowsPriority(60), "project priorities did not replace defaults")
	assert(policy.Lifecycle.AllowReporterClose && policy.Lifecycle.TargetStatusThresholds[50] == projects.Manager &&
		policy.Lifecycle.ReopenStatus == 20, "lifecycle override did not preserve unrelated defaults")
	importedCode := 20
	status, ok := policy.CurrentStatus("new", &importedCode)
	assert(ok && status.Key == "feedback" && status.Code == 20, "stored compatibility identity must take precedence")
	if _, err := operator.Exec(ctx, `UPDATE project_issue_write_policies SET assign_threshold=40, assigned_status=999 WHERE project_id=$1`, policyProject); err != nil {
		t.Fatal(err)
	}
	policy, err = reader.IssueWritePolicy(ctx, observer, policyProject)
	if err != nil {
		t.Fatal(err)
	}
	assert(policy.AssignThreshold == projects.Updater && policy.HandleThreshold == projects.Manager &&
		!policy.Precedes(20, policy.AssignedStatus), "explicit assignment threshold or missing destination handling differs")

	if _, err := operator.Exec(ctx, `UPDATE project_issue_write_policies
		SET statuses='[{"key":"new","code":10},{"key":"feedback","code":20},
		{"key":"awaiting-review","code":65},{"key":"in-progress","code":50},
		{"key":"resolved","code":80},{"key":"closed","code":90}]', assigned_status=50,
		lifecycle='{"resolution_order":[10,20,30,35],"resolution_keys":
		{"10":"open","20":"fixed","30":"reopened","35":"superseded"}}' WHERE project_id=$1`, policyProject); err != nil {
		t.Fatal(err)
	}
	policy, err = reader.IssueWritePolicy(ctx, observer, policyProject)
	if err != nil {
		t.Fatal(err)
	}
	assert(policy.Precedes(65, 50) && !policy.Precedes(50, 65), "legacy numeric order overrode the configured status order")
	resolution, ok := policy.Lifecycle.Resolution(35)
	assert(ok && resolution.Key == "superseded", "configured resolution lost its stored identity")
	_, ok = policy.Lifecycle.Resolution(40)
	assert(!ok, "configured active resolutions did not replace defaults")

	for _, mutation := range []string{
		`UPDATE project_issue_write_policies SET workflow='{"10":null}' WHERE project_id=$1`,
		`UPDATE project_issue_write_policies SET workflow='{}', lifecycle='{"target_status_thresholds":{"50":15}}' WHERE project_id=$1`,
		`UPDATE project_issue_write_policies SET workflow='{}', lifecycle='{"typo":true}' WHERE project_id=$1`,
		`UPDATE project_issue_write_policies SET workflow='{}', lifecycle='{"status_threshold":null}' WHERE project_id=$1`,
	} {
		if _, err := operator.Exec(ctx, mutation, policyProject); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.IssueWritePolicy(ctx, observer, policyProject); !errors.Is(err, projects.ErrInvalidIssueWritePolicy) {
			t.Fatalf("invalid policy did not fail closed: %v", err)
		}
	}
	if _, err := operator.Exec(ctx, `UPDATE projects SET enabled=false WHERE id=$1`, policyProject); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.IssueWritePolicy(ctx, observer, policyProject); !errors.Is(err, projects.ErrUnavailable) {
		t.Fatalf("unavailable project returned an effective policy: %v", err)
	}
}
