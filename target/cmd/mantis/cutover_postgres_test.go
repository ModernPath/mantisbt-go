package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/operations"
)

func TestPilotCutoverScenario(t *testing.T) {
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
	schema := "cutover_cli_" + hex.EncodeToString(nonce[:])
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

	a := buildStartupArtifact(t)
	getenv := func(k string) string {
		switch k {
		case "MANTIS_PILOT_DATABASE_URL":
			return runtimeDSN
		case "MANTIS_APPLICATION_SCHEMA":
			return schema
		default:
			return ""
		}
	}

	// 1. Clean schema -> `mantis cutover readiness` exits 0 with CanExpand=true.
	var cleanOut bytes.Buffer
	if code := runCutover([]string{"cutover", "readiness"}, getenv, &cleanOut); code != 0 {
		t.Fatalf("clean runCutover exit %d: %s", code, cleanOut.String())
	}
	var cleanRes struct {
		CanExpand      bool `json:"can_expand"`
		RuntimeReady   bool `json:"runtime_ready"`
		ExceptionCount int  `json:"exception_count"`
	}
	if err := json.Unmarshal(cleanOut.Bytes(), &cleanRes); err != nil {
		t.Fatalf("decode clean readiness: %v", err)
	}
	if !cleanRes.CanExpand || !cleanRes.RuntimeReady || cleanRes.ExceptionCount != 0 {
		t.Fatalf("unexpected clean readiness: %+v", cleanRes)
	}

	// 2. Seed an unresolved migration_exception -> `mantis cutover readiness` exits 1
	//    and expanded-mode startup refuses before listening.
	const runID = "61000000-0000-4000-8000-000000000001"
	if _, err := admin.Exec(ctx, `
		INSERT INTO `+qSchema+`.migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at)
		VALUES ($1::uuid, 'legacy-1', 1, repeat('a', 64), 'completed', now())`, runID); err != nil {
		t.Fatalf("seed migration_runs: %v", err)
	}
	if _, err := admin.Exec(ctx, `
		INSERT INTO `+qSchema+`.migration_exceptions (run_id, source_instance, entity_group, source_key, reason, detail, recorded_at)
		VALUES ($1::uuid, 'legacy-1', 'issues', '999', 'conflict', 'held', now())`, runID); err != nil {
		t.Fatalf("seed migration_exceptions: %v", err)
	}

	var blockedOut bytes.Buffer
	if code := runCutover([]string{"cutover", "readiness"}, getenv, &blockedOut); code != 1 {
		t.Fatalf("blocked runCutover exit %d, want 1: %s", code, blockedOut.String())
	}
	var blockedRes struct {
		CanExpand      bool `json:"can_expand"`
		ExceptionCount int  `json:"exception_count"`
	}
	if err := json.Unmarshal(blockedOut.Bytes(), &blockedRes); err != nil {
		t.Fatalf("decode blocked readiness: %v", err)
	}
	if blockedRes.CanExpand || blockedRes.ExceptionCount != 1 {
		t.Fatalf("unexpected blocked readiness: %+v", blockedRes)
	}

	cmd := exec.Command(a.binary,
		"-listen", "127.0.0.1:0",
		"-authority", "pilot.test:8443",
		"-accounts", a.accounts,
		"-tls-cert", a.cert,
		"-tls-key", a.key,
	)
	cmd.Env = append(os.Environ(),
		"MANTIS_PILOT_DATABASE_URL="+runtimeDSN,
		"MANTIS_APPLICATION_SCHEMA="+schema,
		"MANTIS_PILOT_COHORT_MODE=expanded",
	)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "expanded") {
		t.Fatalf("expected expanded-mode startup refusal, got err=%v output=%s", err, out)
	}

	// 3. Cohort config permits cohort actor and blocks non-cohort actor.
	cfg, err := operations.ParseCohortConfig(func(k string) string {
		switch k {
		case "MANTIS_PILOT_COHORT_MODE":
			return "pilot"
		case "MANTIS_PILOT_COHORT_ACTORS":
			return "actor-a"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("ParseCohortConfig: %v", err)
	}
	if !cfg.Allows("actor-a") || cfg.Allows("actor-b") {
		t.Fatalf("unexpected cohort Allows results for actor-a/actor-b")
	}
}
