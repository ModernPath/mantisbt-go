package legacy_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacy"
	"mantisbtmodern.local/pilot/internal/migration/legacytest"
)

const instance = "synthetic-mantis-epic-974"

func connect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.RuntimeParams["client_encoding"] = "UTF8"
	config.RuntimeParams["timezone"] = "UTC"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func extract(t *testing.T, dsn, out string, options legacy.Options) (migration.Bundle, error) {
	t.Helper()
	if options.SourceInstance == "" {
		options.SourceInstance = instance
	}
	if options.Projects == nil {
		options.Projects = []int64{751, 752}
	}
	options.Out = out
	return legacy.Extract(context.Background(), connect(t, dsn), options)
}

func noBundle(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a refused extraction wrote a bundle at %s", dir)
	}
	entries, _ := os.ReadDir(filepath.Dir(dir))
	for _, entry := range entries {
		if strings.Contains(entry.Name(), filepath.Base(dir)) {
			t.Fatalf("a refused extraction left %s", entry.Name())
		}
	}
}

func readManifest(t *testing.T, dir string) (migration.Manifest, []byte) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, migration.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest migration.Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest, data
}

// TestCase d9af32e6-8308-419a-86eb-fb7c21a000bb
func TestExtractReadsOneReadOnlySnapshotAndRefusesUnsafeSources(t *testing.T) {
	source := legacytest.New(t)
	out := filepath.Join(t.TempDir(), "bundle")
	// SR-378 c:3fabb269 a write committed after the first group is read stays out of the snapshot.
	var wrote bool
	bundle, err := extract(t, source.Reader, out, legacy.Options{AfterGroup: func(group string) error {
		if !wrote {
			wrote = true
			source.Exec(t, `INSERT INTO mantis_bug_text_table (id, description, steps_to_reproduce, additional_information) VALUES (7699, 'late', '', '');
				INSERT INTO mantis_bug_table (id, project_id, reporter_id, bug_text_id, category_id, summary) VALUES (7699, 751, 7401, 7699, 753, 'Written during extraction');
				INSERT INTO mantis_bugnote_text_table (id, note) VALUES (7799, 'late note');
				INSERT INTO mantis_bugnote_table (id, bug_id, reporter_id, bugnote_text_id) VALUES (7799, 7601, 7401, 7799);
				UPDATE mantis_bug_table SET summary = 'Changed during extraction' WHERE id = 7601`)
		}
		return nil
	}})
	if err != nil {
		t.Fatalf("extraction of the fixture failed: %v", err)
	}
	if !wrote {
		t.Fatal("extraction never reported a group")
	}
	for group, key := range map[string]string{migration.GroupIssues: "7699", migration.GroupNotes: "7799"} {
		for _, row := range bundle.Rows[group] {
			if row.Key == key {
				t.Fatalf("SR-378 c:3fabb269 %s %s written after the snapshot began is in the bundle", group, key)
			}
		}
	}
	for _, row := range bundle.Rows[migration.GroupIssues] {
		if row.Key == "7601" && row.Row.Text("summary") != "Synthetic public issue" {
			t.Fatalf("SR-378 c:3fabb269 issue 7601 has a value committed after the snapshot: %q", row.Row.Text("summary"))
		}
	}
	// SR-378 c:3fabb269 one repeatable-read, read-only transaction in UTC and UTF-8.
	want := migration.Snapshot{Isolation: "repeatable read", ReadOnly: true, TimeZone: "UTC", ClientEncoding: "UTF8"}
	if bundle.Manifest.Snapshot != want {
		t.Fatalf("SR-378 c:3fabb269 snapshot settings %+v, want %+v", bundle.Manifest.Snapshot, want)
	}

	refusals := []struct {
		name, setup, undo, dsn string
		projects               []int64
	}{
		{name: "schema_version", setup: `UPDATE mantis_config_table SET value='214' WHERE config_id='database_version'`,
			undo: `UPDATE mantis_config_table SET value='215' WHERE config_id='database_version'`},
		{name: "table_write", setup: `GRANT UPDATE ON mantis_bug_table TO ` + source.ReaderRole(),
			undo: `REVOKE UPDATE ON mantis_bug_table FROM ` + source.ReaderRole()},
		{name: "table_delete", setup: `GRANT DELETE ON mantis_bugnote_table TO ` + source.ReaderRole(),
			undo: `REVOKE DELETE ON mantis_bugnote_table FROM ` + source.ReaderRole()},
		{name: "column_insert", setup: `GRANT INSERT (username) ON mantis_user_table TO ` + source.ReaderRole(),
			undo: `REVOKE INSERT (username) ON mantis_user_table FROM ` + source.ReaderRole()},
		{name: "superuser", dsn: source.Admin()},
		{name: "missing_project", projects: []int64{751, 999}},
	}
	for _, refusal := range refusals {
		t.Run(refusal.name, func(t *testing.T) {
			if refusal.setup != "" {
				source.Exec(t, refusal.setup)
				defer source.Exec(t, refusal.undo)
			}
			dsn := source.Reader
			if refusal.dsn != "" {
				dsn = refusal.dsn
			}
			dir := filepath.Join(t.TempDir(), "refused")
			// SR-378 c:3fabb269 refuse, exit nonzero and write no bundle.
			if _, err := extract(t, dsn, dir, legacy.Options{Projects: refusal.projects}); !errors.Is(err, legacy.ErrRefused) {
				t.Fatalf("SR-378 c:3fabb269 extraction was not refused: %v", err)
			}
			noBundle(t, dir)
		})
	}
}

// TestCase 7a234af3-cce8-4791-9c53-8722c38a1aac
func TestExtractManifestRecordsIdentityAndDigestsWithoutSecrets(t *testing.T) {
	source := legacytest.New(t, `INSERT INTO mantis_api_token_table (user_id, name, hash, date_created, date_used)
		VALUES (7401, 'epic-974', 'epic974-secret-token-hash', 1735689600, 1735689600)`)
	root := t.TempDir()
	first, second := filepath.Join(root, "a"), filepath.Join(root, "b")
	if _, err := extract(t, source.Reader, first, legacy.Options{Now: func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) }}); err != nil {
		t.Fatalf("first extraction failed: %v", err)
	}
	if _, err := extract(t, source.Reader, second, legacy.Options{Now: func() time.Time { return time.Date(2026, 12, 7, 11, 30, 0, 0, time.UTC) }}); err != nil {
		t.Fatalf("second extraction failed: %v", err)
	}
	manifest, data := readManifest(t, first)
	_, again := readManifest(t, second)
	// SR-378 c:2c0d01d8 no manifest value depends on when extraction ran.
	if !bytes.Equal(data, again) {
		t.Fatal("SR-378 c:2c0d01d8 the manifests of two extractions differ")
	}
	sum := sha256.Sum256(data)
	for dir, at := range map[string]string{first: "2026-12-07T10:00:00Z", second: "2026-12-07T11:30:00Z"} {
		var receipt migration.Receipt
		content, err := os.ReadFile(filepath.Join(dir, migration.ReceiptFile))
		if err != nil || json.Unmarshal(content, &receipt) != nil {
			t.Fatalf("SR-378 c:2c0d01d8 unreadable run receipt: %v", err)
		}
		if receipt.ExtractedAt != at || receipt.ManifestSHA256 != hex.EncodeToString(sum[:]) {
			t.Fatalf("SR-378 c:2c0d01d8 receipt %+v, want time %s and the manifest SHA-256", receipt, at)
		}
	}
	// SR-378 c:2c0d01d8 identity, versions, counts and digests.
	if manifest.SourceInstance != instance || manifest.LegacySchemaVersion != 215 ||
		manifest.ToolVersion != migration.ToolVersion || manifest.TransformVersion != 1 {
		t.Fatalf("SR-378 c:2c0d01d8 manifest identity %+v", manifest)
	}
	counts := map[string]int{"actors": 3, "projects": 2, "hierarchy": 1, "categories": 3, "memberships": 4,
		"issues": 2, "history": 4, "notes": 2, "relationships": 1, "monitors": 2, "attachments": 2}
	for group, count := range counts {
		got := manifest.Groups[group]
		if got.Count != count || len(got.Rows) != count {
			t.Fatalf("SR-378 c:2c0d01d8 group %s counts %d/%d, want %d", group, got.Count, len(got.Rows), count)
		}
		lines, err := os.ReadFile(filepath.Join(first, "rows", group+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range bytes.Split(bytes.TrimRight(lines, "\n"), []byte("\n")) {
			lineSum := sha256.Sum256(line)
			if hex.EncodeToString(lineSum[:]) != got.Rows[i].SHA256 {
				t.Fatalf("SR-378 c:2c0d01d8 %s row %s digest is not the SHA-256 of its canonical JSON", group, got.Rows[i].Key)
			}
		}
		pairs := make([][2]string, 0, len(got.Rows))
		for _, row := range got.Rows {
			pairs = append(pairs, [2]string{row.Key, row.SHA256})
		}
		encoded, _ := json.Marshal(pairs)
		groupSum := sha256.Sum256(encoded)
		if hex.EncodeToString(groupSum[:]) != got.SHA256 {
			t.Fatalf("SR-378 c:2c0d01d8 %s group digest is not the SHA-256 of its sorted key and digest pairs", group)
		}
	}
	// SR-378 c:2c0d01d8 no email, password, cookie string or API token value in the bundle.
	admin, err := pgx.Connect(context.Background(), source.Admin())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	var secrets []string
	rows, err := admin.Query(context.Background(), `SELECT email FROM mantis_user_table UNION ALL SELECT password FROM mantis_user_table
		UNION ALL SELECT cookie_string FROM mantis_user_table UNION ALL SELECT hash FROM mantis_api_token_table`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		if value != "" {
			secrets = append(secrets, value)
		}
	}
	rows.Close()
	if len(secrets) < 10 {
		t.Fatalf("expected fixture secrets to probe, found %d", len(secrets))
	}
	filepath.Walk(first, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		content, _ := os.ReadFile(path)
		for _, secret := range secrets {
			if bytes.Contains(content, []byte(secret)) {
				t.Fatalf("SR-378 c:2c0d01d8 %s holds an account or token secret", path)
			}
		}
		return nil
	})
}

// TestCase 06fc042c-b2eb-4a59-89df-8eff483aa8de
func TestExtractAttachmentsFromDatabaseStorage(t *testing.T) {
	source := legacytest.New(t, `INSERT INTO mantis_bug_file_table
		(id, bug_id, bugnote_id, user_id, diskfile, folder, filename, filesize, file_type, content, date_added) VALUES
		(7813, 7601, 0, 7401, 'empty', '', 'empty.txt', 0, 'text/plain', ''::bytea, 1735689701),
		(7814, 7601, 0, 7401, 'f3a1disk', '/srv/mantis/upload/', 'on-disk.log', 42, 'text/plain', ''::bytea, 1735689702)`)
	out := filepath.Join(t.TempDir(), "bundle")
	bundle, err := extract(t, source.Reader, out, legacy.Options{})
	if err != nil {
		t.Fatalf("extraction failed: %v", err)
	}
	admin, err := pgx.Connect(context.Background(), source.Admin())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	want := map[string]migration.ManifestAttachment{}
	rows, err := admin.Query(context.Background(), `SELECT id::text, bug_id::text, CASE WHEN bugnote_id > 0 THEN bugnote_id::text ELSE '' END,
		filename, file_type, octet_length(content), encode(sha256(content), 'hex') FROM mantis_bug_file_table WHERE id IN (7811, 7812, 7813)`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var a migration.ManifestAttachment
		if err := rows.Scan(&a.Key, &a.IssueKey, &a.NoteKey, &a.Filename, &a.MediaType, &a.Size, &a.SHA256); err != nil {
			t.Fatal(err)
		}
		want[a.Key] = a
	}
	rows.Close()
	if len(want) != 3 {
		t.Fatalf("fixture attachments: %d", len(want))
	}
	// SR-378 c:3cfa80c6 database bytes, owners, name, type, size and SHA-256.
	got := map[string]migration.ManifestAttachment{}
	for _, a := range bundle.Manifest.Attachments {
		got[a.Key] = a
	}
	for key, expected := range want {
		if got[key] != expected {
			t.Fatalf("SR-378 c:3cfa80c6 attachment %s manifest %+v, want %+v", key, got[key], expected)
		}
		content, err := os.ReadFile(migration.AttachmentPath(out, key))
		sum := sha256.Sum256(content)
		if err != nil || int64(len(content)) != expected.Size || hex.EncodeToString(sum[:]) != expected.SHA256 {
			t.Fatalf("SR-378 c:3cfa80c6 attachment %s bytes differ from the database: %v", key, err)
		}
	}
	if got["7812"].NoteKey != "7712" || got["7811"].NoteKey != "" || got["7813"].Size != 0 {
		t.Fatalf("SR-378 c:3cfa80c6 owners or empty file: %+v", got)
	}
	// SR-378 c:3cfa80c6 an attachment stored outside the database is an exception without bytes.
	if _, ok := got["7814"]; ok {
		t.Fatal("SR-378 c:3cfa80c6 the disk-stored attachment is described as staged bytes")
	}
	exceptions := bundle.Manifest.Exceptions
	if len(exceptions) != 1 || exceptions[0] != (migration.ManifestException{Group: "attachments", Key: "7814", Reason: migration.ReasonOutsideDatabase}) {
		t.Fatalf("SR-378 c:3cfa80c6 manifest exceptions %+v", exceptions)
	}
	if _, err := os.Stat(migration.AttachmentPath(out, "7814")); !os.IsNotExist(err) {
		t.Fatal("SR-378 c:3cfa80c6 bytes were written for the disk-stored attachment")
	}
	if bundle.Manifest.Groups["attachments"].Count != 4 {
		t.Fatalf("SR-378 c:3cfa80c6 attachments group count %d, want 4", bundle.Manifest.Groups["attachments"].Count)
	}
}
