package operations_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/operations"
)

func TestCutoverExpansionReadinessGates(t *testing.T) {
	dsn := os.Getenv("MANTIS_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("MANTIS_PILOT_PG_DSN")
	}
	if dsn == "" {
		t.Skip("requires MANTIS_TEST_DATABASE_URL or MANTIS_PILOT_PG_DSN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "cutover_gate_" + hex.EncodeToString(nonce[:])
	owner, runtime := schema+"_owner", schema+"_app"
	qSchema := pgx.Identifier{schema}.Sanitize()
	qOwner := pgx.Identifier{owner}.Sanitize()
	qRuntime := pgx.Identifier{runtime}.Sanitize()
	t.Cleanup(func() {
		admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+qSchema+" CASCADE; DROP ROLE IF EXISTS "+qRuntime+"; DROP ROLE IF EXISTS "+qOwner, pgx.QueryExecModeSimpleProtocol)
	})
	for _, stmt := range []string{
		"CREATE ROLE " + qOwner + " LOGIN",
		"CREATE ROLE " + qRuntime + " LOGIN",
		"CREATE SCHEMA " + qSchema + " AUTHORIZATION " + qOwner,
		"GRANT USAGE ON SCHEMA " + qSchema + " TO " + qRuntime,
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	base, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := base.Query()
	q.Set("search_path", schema)
	base.RawQuery = q.Encode()
	base.User = url.User(owner)
	ownerDSN := base.String()
	base.User = url.User(runtime)
	runtimeDSN := base.String()

	var migOut bytes.Buffer
	if err := operations.RunMigration(ctx, &migOut, "apply", ownerDSN, schema); err != nil {
		t.Fatalf("RunMigration apply: %v\n%s", err, migOut.String())
	}

	ownerConn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownerConn.Exec(ctx, "GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA "+qSchema+" TO "+qRuntime+"; REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON TABLE "+qSchema+".schema_migrations FROM "+qRuntime); err != nil {
		ownerConn.Close(context.Background())
		t.Fatal(err)
	}
	ownerConn.Close(context.Background())

	pool, err := pgxpool.New(ctx, runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Empty migration_exceptions + valid schema -> CanExpand == true.
	res, err := operations.CanExpand(ctx, pool, schema)
	if err != nil {
		t.Fatalf("CanExpand clean: %v", err)
	}
	if !res.CanExpand || !res.RuntimeReady || res.ExceptionCount != 0 {
		t.Fatalf("expected CanExpand=true, got %+v", res)
	}

	// Insert an unresolved migration_exception -> CanExpand == false.
	const runID = "60000000-0000-4000-8000-000000000001"
	if _, err := pool.Exec(ctx, `
		INSERT INTO migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at)
		VALUES ($1::uuid, 'legacy-1', 1, repeat('a', 64), 'completed', now())`, runID); err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO migration_exceptions (run_id, source_instance, entity_group, source_key, reason, detail, recorded_at)
		VALUES ($1::uuid, 'legacy-1', 'issues', '999', 'conflict', 'held', now())`, runID); err != nil {
		t.Fatalf("seed exception: %v", err)
	}
	resBlocked, err := operations.CanExpand(ctx, pool, schema)
	if err != nil {
		t.Fatalf("CanExpand blocked: %v", err)
	}
	if resBlocked.CanExpand || resBlocked.ExceptionCount != 1 {
		t.Fatalf("expected CanExpand=false with 1 exception, got %+v", resBlocked)
	}
}

func TestRollbackDrillAndPostSwitchInventory(t *testing.T) {
	pool := openOpsTestPool(t)
	ctx := context.Background()

	const (
		projID = "70000000-0000-4000-8000-000000000001"
		catID  = "70000000-0000-4000-8000-000000000002"
		issID  = "70000000-0000-4000-8000-000000000003"
	)

	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'P', true, true)`, projID); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'C', true)`, catID, projID); err != nil {
		t.Fatalf("seed category: %v", err)
	}

	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	baseline, err := operations.CaptureRollbackBaseline(ctx, pool)
	if err != nil {
		t.Fatalf("CaptureRollbackBaseline: %v", err)
	}

	// 1. Zero post-T0 writes -> ZeroWrites == true.
	repZero, err := operations.RollbackInventory(ctx, pool, t0, baseline)
	if err != nil {
		t.Fatalf("RollbackInventory zero: %v", err)
	}
	if !repZero.ZeroWrites || len(repZero.IssueRecords) != 0 || len(repZero.UnsupportedOperations) != 0 {
		t.Fatalf("expected ZeroWrites=true, got %+v", repZero)
	}

	// 2. Post-T0 issue + receipt + role write -> ZeroWrites == false, issue record + unsupported exception.
	if _, err := pool.Exec(ctx, `
		INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, 'a1', 'Post', 'd', '', '', 'new', 'open', 'public', '2026-06-02T00:00:00Z', '2026-06-02T00:00:00Z')`,
		issID, projID, catID); err != nil {
		t.Fatalf("insert post-T0 issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO issue_submission_receipts (actor_id, project_id, submission_key, fingerprint, issue_id)
		VALUES ('a1', $1::uuid, 'native:k-99', '\x0102'::bytea, $2::uuid)`, projID, issID); err != nil {
		t.Fatalf("insert receipt: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, 'a1', 25)`, projID); err != nil {
		t.Fatalf("insert role: %v", err)
	}

	repPost, err := operations.RollbackInventory(ctx, pool, t0, baseline)
	if err != nil {
		t.Fatalf("RollbackInventory post: %v", err)
	}
	if repPost.ZeroWrites || len(repPost.IssueRecords) != 1 || repPost.IssueRecords[0].IdempotencyKey != "native:k-99" || len(repPost.UnsupportedOperations) != 1 {
		t.Fatalf("unexpected post-write rollback inventory: %+v", repPost)
	}
}
