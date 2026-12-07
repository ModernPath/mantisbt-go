package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacytest"
)

// TestCase fca8ba98-770c-46bc-8c66-8d353b9bcb73
func TestImportRehearsalRepeatsExtractAndLoad(t *testing.T) {
	source := legacytest.New(t)
	fixture := provisionImport(t)
	binary := buildImportBinary(t)
	root := t.TempDir()
	legacyEnv := []string{"MANTIS_LEGACY_DATABASE_URL=" + source.Reader}
	importEnv := []string{"MANTIS_IMPORT_DATABASE_URL=" + fixture.importDSN(t), "MANTIS_APPLICATION_SCHEMA=" + fixture.schema}
	actorMap := writeActorMap(t, migration.ActorMap{7401: "actor-7401", 7402: "actor-7402"})

	// UR-316 c:2c6a2d52 two extractions write byte-identical manifests; each time is in its receipt.
	var manifests [][]byte
	var receipts []migration.Receipt
	for _, name := range []string{"first", "second"} {
		dir := filepath.Join(root, name)
		status, _, stderr := runCommand(t, binary, legacyEnv, "import", "extract", "--source-instance", sourceInstance, "--projects", "751,752", "--out", dir)
		if status != 0 {
			t.Fatalf("UR-316 c:2c6a2d52 extract %s exited %d: %s", name, status, stderr)
		}
		manifest, err := os.ReadFile(filepath.Join(dir, migration.ManifestFile))
		if err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, manifest)
		var receipt migration.Receipt
		content, _ := os.ReadFile(filepath.Join(dir, migration.ReceiptFile))
		if err := json.Unmarshal(content, &receipt); err != nil || receipt.ExtractedAt == "" {
			t.Fatalf("UR-316 c:2c6a2d52 extraction %s has no receipt time: %v", name, err)
		}
		if bytes.Contains(manifest, []byte(receipt.ExtractedAt)) {
			t.Fatal("UR-316 c:2c6a2d52 the extraction time is inside the manifest")
		}
		receipts = append(receipts, receipt)
	}
	if !bytes.Equal(manifests[0], manifests[1]) {
		t.Fatal("UR-316 c:2c6a2d52 the two manifests differ")
	}
	bundle := filepath.Join(root, "first")

	// UR-316 c:2c6a2d52 the first load exits 0 and the report adds up to the manifest.
	if status, _, stderr := runCommand(t, binary, append(importEnv, "MANTIS_LEGACY_DATABASE_URL="), "import", "load", "--bundle", bundle, "--actor-map", actorMap); status != 0 {
		t.Fatalf("UR-316 c:2c6a2d52 first load exited %d: %s", status, stderr)
	}
	status, stdout, stderr := runCommand(t, binary, importEnv, "import", "report", "--bundle", bundle, "--json")
	if status != 0 {
		t.Fatalf("UR-316 c:2c6a2d52 report exited %d: %s", status, stderr)
	}
	var report migration.Report
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("UR-316 c:2c6a2d52 unreadable report: %v", err)
	}
	var manifest migration.Manifest
	if err := json.Unmarshal(manifests[0], &manifest); err != nil {
		t.Fatal(err)
	}
	if len(report.Groups) != len(migration.Groups) {
		t.Fatalf("UR-316 c:2c6a2d52 report lists %d groups", len(report.Groups))
	}
	for _, group := range report.Groups {
		if group.Loaded+group.Held != manifest.Groups[group.Group].Count || group.Changed != 0 || group.NotLoaded != 0 {
			t.Fatalf("UR-316 c:2c6a2d52 %s loaded %d + held %d != manifest %d", group.Group, group.Loaded, group.Held, manifest.Groups[group.Group].Count)
		}
	}
	// SR-381 c:7842821f the fixture's issue 7602 is held for its inactive reporter and absent history actor.
	if reason, _ := fixture.exception(t, "issues", "7602"); reason != migration.ReasonUnmappedActor {
		t.Fatalf("UR-316 c:2c6a2d52 issue 7602 exception %q", reason)
	}
	if _, text, _ := runCommand(t, binary, importEnv, "import", "report", "--bundle", bundle); !strings.Contains(text, "issues") || !strings.Contains(text, "7602") {
		t.Fatalf("UR-316 c:2c6a2d52 operator report lacks the groups or the held issue: %s", text)
	}

	after := fixture.digests(t)
	exceptions := fixture.count(t, `SELECT count(*) FROM @.migration_exceptions`)
	runs := fixture.count(t, `SELECT count(*) FROM @.migration_runs`)

	// UR-316 c:2c6a2d52 the second load exits 0 and changes no domain table or key map.
	if status, _, stderr := runCommand(t, binary, importEnv, "import", "load", "--bundle", bundle, "--actor-map", actorMap); status != 0 {
		t.Fatalf("UR-316 c:2c6a2d52 second load exited %d: %s", status, stderr)
	}
	if again := fixture.digests(t); !maps.Equal(after, again) {
		for table := range after {
			if after[table] != again[table] {
				t.Errorf("UR-316 c:2c6a2d52 the second load changed %s", table)
			}
		}
		t.FailNow()
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.migration_exceptions`); got != exceptions {
		t.Fatalf("UR-316 c:2c6a2d52 the second load recorded %d exceptions again", got-exceptions)
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.migration_runs`); got != runs+1 {
		t.Fatalf("UR-316 c:2c6a2d52 runs %d after the second load, want %d", got, runs+1)
	}
	if receipts[0].ManifestSHA256 != receipts[1].ManifestSHA256 {
		t.Fatal("UR-316 c:2c6a2d52 receipts name different manifests")
	}
}

// TestCase 2a0b9141-4430-468e-8bfc-19d7b7741956
func TestImportLoadRefusesTamperedBundle(t *testing.T) {
	source := legacytest.New(t)
	fixture := provisionImport(t)
	binary := buildImportBinary(t)
	root := t.TempDir()
	original := filepath.Join(root, "original")
	if status, _, stderr := runCommand(t, binary, []string{"MANTIS_LEGACY_DATABASE_URL=" + source.Reader},
		"import", "extract", "--source-instance", sourceInstance, "--projects", "751,752", "--out", original); status != 0 {
		t.Fatalf("extract exited %d: %s", status, stderr)
	}
	importEnv := []string{"MANTIS_IMPORT_DATABASE_URL=" + fixture.importDSN(t), "MANTIS_APPLICATION_SCHEMA=" + fixture.schema}
	actorMap := writeActorMap(t, fixtureActors)
	before := fixture.digests(t)
	for _, tamper := range []struct {
		name, file, from, to string
		names                []string
	}{
		{name: "changed_issue_key", file: "issues.jsonl", from: `"id":7601`, to: `"id":7699`, names: []string{"issues", "7699"}},
		{name: "changed_note_body", file: "notes.jsonl", from: "Public synthetic note", to: "Tampered synthetic note", names: []string{"notes", "7711"}},
	} {
		t.Run(tamper.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "bundle")
			if err := os.CopyFS(dir, os.DirFS(original)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "rows", tamper.file)
			content, err := os.ReadFile(path)
			if err != nil || !bytes.Contains(content, []byte(tamper.from)) {
				t.Fatalf("tamper fixture: %v", err)
			}
			lines := bytes.Count(content, []byte("\n"))
			content = bytes.Replace(content, []byte(tamper.from), []byte(tamper.to), 1)
			if bytes.Count(content, []byte("\n")) != lines {
				t.Fatal("tampering changed the row count")
			}
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			// UR-316 c:bf1a92c0 exit nonzero before writing any row, naming the group and source key.
			status, _, stderr := runCommand(t, binary, importEnv, "import", "load", "--bundle", dir, "--actor-map", actorMap)
			if status == 0 {
				t.Fatal("UR-316 c:bf1a92c0 the tampered bundle loaded")
			}
			for _, name := range tamper.names {
				if !strings.Contains(stderr, name) {
					t.Fatalf("UR-316 c:bf1a92c0 the refusal does not name %q: %s", name, stderr)
				}
			}
			if after := fixture.digests(t); !maps.Equal(before, after) {
				t.Fatal("UR-316 c:bf1a92c0 the refused load wrote a row")
			}
			for _, table := range fixture.tables(t, true) {
				if got := fixture.count(t, `SELECT count(*) FROM @.`+table); got != 0 {
					t.Fatalf("UR-316 c:bf1a92c0 the refused load wrote %d rows to %s", got, table)
				}
			}
		})
	}
}
