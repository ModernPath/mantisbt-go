package operations_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/operations"
)

func openLegacyArchiveTestPool(t *testing.T) *pgxpool.Pool {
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
	schemaRaw, err := os.ReadFile(filepath.Join("..", "migration", "testdata", "legacy_schema_215.sql"))
	if err != nil {
		t.Fatalf("read legacy schema: %v", err)
	}
	if _, err := conn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	if _, err := conn.Exec(ctx, string(schemaRaw)); err != nil {
		t.Fatalf("apply legacy schema: %v", err)
	}
	_ = conn.Close(ctx)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestArchiveBundleExportVerifyAndTamper(t *testing.T) {
	pool := openLegacyArchiveTestPool(t)
	ctx := context.Background()

	for _, stmt := range []string{
		`INSERT INTO mantis_news_table (id, project_id, poster_id, headline, body, date_posted) VALUES (1, 10, 2, 'Hello', 'Body', 1700000000)`,
		`INSERT INTO mantis_sponsorship_table (id, bug_id, user_id, amount, paid, date_submitted) VALUES (1, 50, 2, 100, true, 1700000001)`,
		`INSERT INTO mantis_project_file_table (id, project_id, title, filename, filesize, content, date_added) VALUES (1, 10, 'Spec', 'spec.pdf', 42, '\x0102'::bytea, 1700000002)`,
		`INSERT INTO mantis_plugin_table (basename, enabled, priority, protected) VALUES ('MantisGraph', true, 3, false)`,
		`INSERT INTO mantis_config_table (config_id, project_id, user_id, type, value) VALUES ('show_version', 0, 0, 1, '1')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed legacy row: %v", err)
		}
	}

	disp := operations.ArchiveDispositions{
		News:         operations.ArchiveKeep,
		Sponsorships: operations.ArchiveDrop,
		ProjectFiles: operations.ArchiveRetain,
		PluginConfig: operations.ArchiveKeep,
	}
	outDir := filepath.Join(t.TempDir(), "archive")
	manifest, err := operations.ExportArchive(ctx, pool, disp, outDir)
	if err != nil {
		t.Fatalf("ExportArchive: %v", err)
	}
	if len(manifest.Files) != 5 {
		t.Fatalf("expected 5 archive files, got %d", len(manifest.Files))
	}
	if err := operations.VerifyArchive(outDir); err != nil {
		t.Fatalf("VerifyArchive clean: %v", err)
	}

	// Determinism: second export produces identical manifest digests.
	outDir2 := filepath.Join(t.TempDir(), "archive2")
	manifest2, err := operations.ExportArchive(ctx, pool, disp, outDir2)
	if err != nil || len(manifest2.Files) != len(manifest.Files) || manifest2.Files[0].SHA256 != manifest.Files[0].SHA256 {
		t.Fatalf("determinism check failed: m1=%+v m2=%+v err=%v", manifest, manifest2, err)
	}

	// Invalid disposition -> ErrArchiveInvalidDisposition.
	if _, err := operations.ExportArchive(ctx, pool, operations.ArchiveDispositions{News: "unknown"}, outDir2); !errors.Is(err, operations.ErrArchiveInvalidDisposition) {
		t.Fatalf("expected ErrArchiveInvalidDisposition, got %v", err)
	}

	// Missing file -> ErrArchiveMissingFile.
	if err := os.Remove(filepath.Join(outDir2, "config.json")); err != nil {
		t.Fatalf("remove config.json: %v", err)
	}
	if err := operations.VerifyArchive(outDir2); !errors.Is(err, operations.ErrArchiveMissingFile) {
		t.Fatalf("expected ErrArchiveMissingFile, got %v", err)
	}

	// Tamper with news.json -> VerifyArchive detects mismatch.
	if err := os.WriteFile(filepath.Join(outDir, "news.json"), []byte(`[{"tampered":true}]`), 0o644); err != nil {
		t.Fatalf("tamper write: %v", err)
	}
	if err := operations.VerifyArchive(outDir); !errors.Is(err, operations.ErrArchiveTampered) {
		t.Fatalf("expected ErrArchiveTampered, got %v", err)
	}
}
