package operations_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/issues"
	issuestore "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/operations"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func openOpsTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MANTIS_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("MANTIS_PILOT_PG_DSN")
	}
	if dsn == "" {
		t.Skip("MANTIS_TEST_DATABASE_URL / MANTIS_PILOT_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	migCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	migCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	migConn, err := pgx.ConnectConfig(ctx, migCfg)
	if err != nil {
		t.Fatalf("connect migration conn: %v", err)
	}

	migrationDir := filepath.Join("..", "..", "migrations")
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

type stubProfiles struct{}

func (stubProfiles) Username(actorID string) (string, bool) { return actorID, true }

func TestReconcileManifestScenarioAndChecks(t *testing.T) {
	pool := openOpsTestPool(t)
	ctx := context.Background()

	const (
		actorRep = "actor-rep"
		actorRev = "actor-revoked"
		projID   = "10000000-0000-4000-8000-000000000001"
		catID    = "10000000-0000-4000-8000-000000000002"
		issPub   = "20000000-0000-4000-8000-000000000001"
		issPriv  = "20000000-0000-4000-8000-000000000002"
		attID    = "30000000-0000-4000-8000-000000000001"
	)
	attBytes := []byte("attachment-payload-bytes")
	attSum := sha256.Sum256(attBytes)
	attSHA := hex.EncodeToString(attSum[:])
	role25 := int16(25)
	histCount := 1

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO legacy_actor_aliases (legacy_actor_id, actor_id) VALUES (101, $1)`, []any{actorRep}},
		{`INSERT INTO projects (id, name, enabled, is_public, legacy_project_id) VALUES ($1::uuid, 'Proj 1', true, false, 11)`, []any{projID}},
		{`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'General', true)`, []any{catID, projID}},
		{`INSERT INTO project_actor_roles (actor_id, role_level) VALUES ($1, 25), ($2, 25)`, []any{actorRep, actorRev}},
		{`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 25)`, []any{projID, actorRep}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, legacy_issue_id) VALUES
			($1::uuid, $3::uuid, $4::uuid, $5, 'Pub', 'D', '', '', 'new', 'open', 'public', 501),
			($2::uuid, $3::uuid, $4::uuid, $5, 'Priv', 'D', '', '', 'new', 'open', 'private', 502)`, []any{issPub, issPriv, projID, catID, actorRep}},
		{`INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1::uuid, $2, 'issue_created')`, []any{issPub, actorRep}},
		{`INSERT INTO issue_attachments (id, issue_id, uploader_id, filename, media_type, byte_count, bytes) VALUES ($1::uuid, $2::uuid, $3, 'a.txt', 'text/plain', $4, $5)`, []any{attID, issPub, actorRep, len(attBytes), attBytes}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	histDigest := operations.CanonicalFieldDigest(map[string]any{
		"tuples": []map[string]any{{"actor_id": actorRep, "event_type": "issue_created"}},
	})
	manifest := operations.ReconcileManifest{
		SourceInstance: "legacy-1",
		Entries: []operations.ReconcileEntry{
			{Group: "actors", SourceKey: "101", TargetID: actorRep, Disposition: operations.DispositionImported},
			{Group: "actors", SourceKey: "102", Disposition: operations.DispositionExcluded},
			{Group: "actors", SourceKey: "103", Disposition: operations.DispositionArchived},
			{Group: "actors", SourceKey: "104", Disposition: operations.DispositionHeld},
			{Group: "projects", SourceKey: "11", TargetID: projID, Disposition: operations.DispositionImported, FieldDigest: operations.CanonicalFieldDigest(map[string]any{"name": "Proj 1", "enabled": true, "is_public": false})},
			{Group: "memberships", SourceKey: "11:101", TargetID: projID + ":" + actorRep, Disposition: operations.DispositionImported, RoleLevel: &role25},
			{Group: "issues", SourceKey: "501", TargetID: issPub, Disposition: operations.DispositionImported, FieldDigest: operations.CanonicalFieldDigest(map[string]any{"summary": "Pub", "description": "D", "status": "new", "visibility": "public"})},
			{Group: "issues", SourceKey: "502", TargetID: issPriv, Disposition: operations.DispositionImported, FieldDigest: operations.CanonicalFieldDigest(map[string]any{"summary": "Priv", "description": "D", "status": "new", "visibility": "private"})},
			{Group: "history", SourceKey: "501", TargetID: issPub, Disposition: operations.DispositionImported, Cardinality: &histCount, FieldDigest: histDigest},
			{Group: "attachments", SourceKey: "901", TargetID: attID, Disposition: operations.DispositionImported, FileSHA256: attSHA},
		},
	}

	// 1. Clean run -> OK.
	rep, err := operations.Reconcile(ctx, pool, manifest)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !rep.OK || len(rep.Mismatches) != 0 {
		t.Fatalf("expected clean reconcile, got %+v", rep)
	}

	// 2. Break test: mutated attachment SHA-256 fails naming key.
	broken := manifest
	broken.Entries = append([]operations.ReconcileEntry(nil), manifest.Entries...)
	broken.Entries[len(broken.Entries)-1].FileSHA256 = strings.Repeat("0", 64)
	repBreak, err := operations.Reconcile(ctx, pool, broken)
	if err != nil {
		t.Fatalf("Reconcile break: %v", err)
	}
	if repBreak.OK || len(repBreak.Mismatches) != 1 || repBreak.Mismatches[0].Kind != "sha256_mismatch" || repBreak.Mismatches[0].SourceKey != "901" || repBreak.Mismatches[0].TargetID != attID {
		t.Fatalf("expected sha256_mismatch naming key 901/%s, got %+v", attID, repBreak)
	}

	// 2b. Break test: ordered history digest mismatch fails.
	brokenHist := manifest
	brokenHist.Entries = append([]operations.ReconcileEntry(nil), manifest.Entries...)
	brokenHist.Entries[8].FieldDigest = strings.Repeat("f", 64)
	if repH, err := operations.Reconcile(ctx, pool, brokenHist); err != nil || repH.OK || len(repH.Mismatches) != 1 || repH.Mismatches[0].Kind != "digest_mismatch" {
		t.Fatalf("expected ordered history digest_mismatch, got %+v err=%v", repH, err)
	}

	// 3. Protected visibility check: actorRep reads private issue; revoked actorRev gets ErrIssueUnavailable.
	projReader := projectstore.New(pool)
	issueReading := issues.NewReading(issuestore.NewIssueReader(pool, projReader, stubProfiles{}))
	if _, err := issueReading.GetIssue(ctx, actorRep, issPriv); err != nil {
		t.Fatalf("authorized actor should read private issue: %v", err)
	}
	if _, err := issueReading.GetIssue(ctx, actorRev, issPriv); err != issues.ErrIssueUnavailable {
		t.Fatalf("revoked actor should get ErrIssueUnavailable, got %v", err)
	}
}
