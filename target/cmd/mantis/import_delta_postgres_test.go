package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/operations"
)

func TestCutoverFinalDeltaScenario(t *testing.T) {
	baseDSN := os.Getenv("MANTIS_PILOT_PG_DSN")
	if baseDSN == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "delta_cli_" + hex.EncodeToString(nonce[:])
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

	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schema)
	parsed.RawQuery = q.Encode()
	parsed.User = url.User(owner)
	ownerDSN := parsed.String()
	parsed.User = url.User(runtime)
	runtimeDSN := parsed.String()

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

	const (
		runID  = "51000000-0000-4000-8000-000000000001"
		projID = "51000000-0000-4000-8000-000000000002"
		catID  = "51000000-0000-4000-8000-000000000003"
		issUpd = "51000000-0000-4000-8000-000000000004"
	)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO ` + qSchema + `.migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at) VALUES ($1::uuid, 'legacy-1', 1, repeat('a', 64), 'running', now())`, []any{runID}},
		{`INSERT INTO ` + qSchema + `.projects (id, name, enabled, is_public) VALUES ($1::uuid, 'P', true, true)`, []any{projID}},
		{`INSERT INTO ` + qSchema + `.project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'C', true)`, []any{catID, projID}},
		{`INSERT INTO ` + qSchema + `.issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, created_at, updated_at) VALUES ($1::uuid, $2::uuid, $3::uuid, 'a1', 'Before', 'd', '', '', 'new', 'open', 'public', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, []any{issUpd, projID, catID}},
	} {
		if _, err := admin.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed delta cli: %v", err)
		}
	}

	manifestPath := filepath.Join(t.TempDir(), "delta.json")
	ops := []migration.DeltaOp{
		{Action: migration.DeltaUpdate, Group: migration.GroupIssues, SourceKey: "101", TargetID: issUpd, Summary: "AfterCLI"},
	}
	raw, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, 0600); err != nil {
		t.Fatal(err)
	}

	getenv := func(k string) string {
		switch k {
		case "MANTIS_IMPORT_DATABASE_URL":
			return ownerDSN
		case "MANTIS_PILOT_DATABASE_URL":
			return runtimeDSN
		case "MANTIS_APPLICATION_SCHEMA":
			return schema
		default:
			return ""
		}
	}

	// 1. Clean probe-drift before delta -> exit 0.
	var probeOut, probeErr bytes.Buffer
	if code := runImport([]string{"import", "probe-drift", "--since", "2026-06-01T00:00:00Z"}, getenv, &probeOut, &probeErr); code != 0 {
		t.Fatalf("probe-drift before delta exit %d: out=%s err=%s", code, probeOut.String(), probeErr.String())
	}

	// 2. Apply delta via CLI -> exit 0.
	var deltaOut, deltaErr bytes.Buffer
	if code := runImport([]string{"import", "delta", "--manifest", manifestPath, "--run-id", runID}, getenv, &deltaOut, &deltaErr); code != 0 {
		t.Fatalf("import delta exit %d: out=%s err=%s", code, deltaOut.String(), deltaErr.String())
	}

	// 3. probe-drift after delta -> exit 1 (drift detected).
	var driftOut, driftErr bytes.Buffer
	if code := runImport([]string{"import", "probe-drift", "--since", "2026-06-01T00:00:00Z"}, getenv, &driftOut, &driftErr); code != 1 {
		t.Fatalf("probe-drift after delta exit %d, want 1: out=%s err=%s", code, driftOut.String(), driftErr.String())
	}
}
