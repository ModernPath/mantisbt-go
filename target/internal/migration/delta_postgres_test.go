package migration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/migration"
)

type stubDeltaPorts struct {
	migration.Ports
}

func (stubDeltaPorts) DeleteEntity(ctx context.Context, tx pgx.Tx, group, targetID string) error {
	if group == migration.GroupIssues {
		_, err := tx.Exec(ctx, `DELETE FROM issues WHERE id=$1::uuid`, targetID)
		return err
	}
	return nil
}

func (stubDeltaPorts) UpdateEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	if op.Group == migration.GroupIssues {
		_, err := tx.Exec(ctx, `UPDATE issues SET summary=$2, updated_at=now() WHERE id=$1::uuid`, op.TargetID, op.Summary)
		return err
	}
	return nil
}

func (stubDeltaPorts) InsertEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	if op.Group == migration.GroupIssues {
		_, err := tx.Exec(ctx, `
			INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
			SELECT $1::uuid, p.id, c.id, 'a1', $2, 'd', '', '', 'new', 'open', 'public'
			FROM projects p JOIN project_categories c ON c.project_id=p.id LIMIT 1`, op.TargetID, op.Summary)
		return err
	}
	return nil
}

func openDeltaTestPool(t *testing.T) *pgxpool.Pool {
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

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	migDir := filepath.Join("..", "..", "migrations")
	entries, err := os.ReadDir(migDir)
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	if _, err := conn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Join(migDir, f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if _, err := conn.Exec(ctx, string(raw)); err != nil {
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	_ = conn.Close(ctx)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type recordingDeltaPorts struct {
	stubDeltaPorts
	calls     *[]string
	failAfter int
}

func (p recordingDeltaPorts) DeleteEntity(ctx context.Context, tx pgx.Tx, group, targetID string) error {
	*p.calls = append(*p.calls, "delete:"+targetID)
	if p.failAfter > 0 && len(*p.calls) >= p.failAfter {
		return errors.New("injected delta failure")
	}
	return p.stubDeltaPorts.DeleteEntity(ctx, tx, group, targetID)
}

func (p recordingDeltaPorts) UpdateEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	*p.calls = append(*p.calls, "update:"+op.SourceKey)
	if p.failAfter > 0 && len(*p.calls) >= p.failAfter {
		return errors.New("injected delta failure")
	}
	return p.stubDeltaPorts.UpdateEntity(ctx, tx, op)
}

func (p recordingDeltaPorts) InsertEntity(ctx context.Context, tx pgx.Tx, op migration.DeltaOp) error {
	*p.calls = append(*p.calls, "insert:"+op.SourceKey)
	if p.failAfter > 0 && len(*p.calls) >= p.failAfter {
		return errors.New("injected delta failure")
	}
	return p.stubDeltaPorts.InsertEntity(ctx, tx, op)
}

func TestFinalDeltaOrderResumeAndBreak(t *testing.T) {
	pool := openDeltaTestPool(t)
	ctx := context.Background()

	const (
		runID  = "50000000-0000-4000-8000-000000000001"
		projID = "50000000-0000-4000-8000-000000000002"
		catID  = "50000000-0000-4000-8000-000000000003"
		issDel = "50000000-0000-4000-8000-000000000004"
		issUpd = "50000000-0000-4000-8000-000000000005"
		issIns = "50000000-0000-4000-8000-000000000006"
	)

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at) VALUES ($1::uuid, 'legacy-1', 1, repeat('a', 64), 'running', now())`, []any{runID}},
		{`INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'P', true, true)`, []any{projID}},
		{`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'C', true)`, []any{catID, projID}},
		{`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, created_at, updated_at) VALUES
			($1::uuid, $3::uuid, $4::uuid, 'a1', 'ToDelete', 'd', '', '', 'new', 'open', 'public', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'),
			($2::uuid, $3::uuid, $4::uuid, 'a1', 'Before', 'd', '', '', 'new', 'open', 'public', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, []any{issDel, issUpd, projID, catID}},
	} {
		if _, err := pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed delta: %v", err)
		}
	}

	freeze := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	driftBefore, err := migration.ProbeDrift(ctx, pool, freeze)
	if err != nil || !driftBefore.Clean {
		t.Fatalf("expected clean drift before delta, got %+v err=%v", driftBefore, err)
	}

	ops := []migration.DeltaOp{
		{Action: migration.DeltaUpdate, Group: migration.GroupIssues, SourceKey: "2", TargetID: issUpd, Summary: "After"},
		{Action: migration.DeltaDelete, Group: migration.GroupIssues, SourceKey: "1", TargetID: issDel},
		{Action: migration.DeltaInsert, Group: migration.GroupIssues, SourceKey: "3", TargetID: issIns, Summary: "Inserted"},
	}

	// Interrupt after op 2 (delete succeeds, update fails before commit).
	var calls []string
	if _, err := migration.ApplyDelta(ctx, pool, recordingDeltaPorts{calls: &calls, failAfter: 2}, runID, ops); err == nil {
		t.Fatal("expected injected failure on second op")
	}
	// Resume from checkpoint: only update and insert remain (applied == 2) in delete -> update -> insert order.
	applied, err := migration.ApplyDelta(ctx, pool, recordingDeltaPorts{calls: &calls}, runID, ops)
	if err != nil || applied != 2 {
		t.Fatalf("resumed ApplyDelta: applied=%d err=%v (calls=%v)", applied, err, calls)
	}
	wantCalls := []string{"delete:" + issDel, "update:2", "update:2", "insert:3"}
	if len(calls) != len(wantCalls) {
		t.Fatalf("unexpected call sequence %v, want %v", calls, wantCalls)
	}
	for i := range wantCalls {
		if calls[i] != wantCalls[i] {
			t.Fatalf("call[%d]=%s, want %s (all=%v)", i, calls[i], wantCalls[i], calls)
		}
	}

	// Clean resume with no remaining ops -> applied=0, err=nil.
	if resApplied, err := migration.ApplyDelta(ctx, pool, stubDeltaPorts{}, runID, ops); err != nil || resApplied != 0 {
		t.Fatalf("clean resume: applied=%d err=%v", resApplied, err)
	}

	// Tamper checkpoint digest -> ErrTamperedCheckpoint on resume.
	if _, err := pool.Exec(ctx, `UPDATE migration_checkpoints SET cursor_digest='tampered' WHERE run_id=$1::uuid`, runID); err != nil {
		t.Fatalf("tamper checkpoint: %v", err)
	}
	if _, err := migration.ApplyDelta(ctx, pool, stubDeltaPorts{}, runID, ops); !errors.Is(err, migration.ErrTamperedCheckpoint) {
		t.Fatalf("expected ErrTamperedCheckpoint, got %v", err)
	}

	// ProbeDrift now sees updated_at >= freeze on issUpd -> Clean == false.
	driftAfter, err := migration.ProbeDrift(ctx, pool, freeze)
	if err != nil || driftAfter.Clean {
		t.Fatalf("expected drift after update, got %+v err=%v", driftAfter, err)
	}
}
