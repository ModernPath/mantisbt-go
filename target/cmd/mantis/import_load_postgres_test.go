package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacytest"
)

var stageOrder = []string{"actors", "projects", "categories", "memberships", "issues", "notes", "relationships", "monitors", "attachments"}

// failingHistory fails the history write after the issue write. EC-3
type failingHistory struct{ importPorts }

func (failingHistory) InsertIssueHistory(context.Context, pgx.Tx, migration.HistoryEvent) (int64, error) {
	return 0, errors.New("injected history failure")
}

// TestCase 306fbcf7-50cc-4b6a-89ac-7f9d7a3378a3
func TestLoadCommitsBatchesInDependencyOrder(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	var groups []string
	issueSeen := false
	result := fixture.mustLoad(t, bundle, migration.LoadOptions{BatchRows: 1, AfterCommit: func(sequence int, group, key string) error {
		groups = append(groups, group)
		// SR-379 c:8f011ba0 each batch commits its checkpoint with its rows and key-map entries.
		if got := fixture.count(t, `SELECT count(*) FROM @.migration_checkpoints`); got != sequence {
			t.Fatalf("SR-379 c:8f011ba0 %d checkpoints after batch %d", got, sequence)
		}
		var lastGroup, lastKey string
		if err := fixture.admin.QueryRow(t.Context(), `SELECT entity_group, last_source_key FROM `+fixture.schema+`.migration_checkpoints
			ORDER BY committed_at DESC, sequence DESC LIMIT 1`).Scan(&lastGroup, &lastKey); err != nil || lastGroup != group || lastKey != key {
			t.Fatalf("SR-379 c:8f011ba0 checkpoint %s %s, want %s %s: %v", lastGroup, lastKey, group, key, err)
		}
		issues := fixture.count(t, `SELECT count(*) FROM @.issues WHERE legacy_issue_id=7601`)
		history := fixture.count(t, `SELECT count(*) FROM @.issue_history h JOIN @.issues i ON i.id=h.issue_id WHERE i.legacy_issue_id=7601`)
		if group == "issues" && key == "7601" {
			issueSeen = true
			// SR-379 c:8f011ba0 the issue and its history events commit in the same batch.
			if issues != 1 || history != 1 || !fixture.mapped(t, "issues", "7601") || !fixture.mapped(t, "history", "7821") {
				t.Fatalf("SR-379 c:8f011ba0 issue 7601 batch committed issue=%d history=%d", issues, history)
			}
		} else if !issueSeen && (issues != 0 || history != 0) {
			t.Fatal("SR-379 c:8f011ba0 issue 7601 was written before its batch")
		}
		// SR-379 c:8f011ba0 every committed Go row has its key-map entry in the same batch.
		if mapped, rows := fixture.count(t, `SELECT count(*) FROM @.migration_key_map WHERE entity_group='projects'`),
			fixture.count(t, `SELECT count(*) FROM @.projects`); mapped != rows {
			t.Fatalf("SR-379 c:8f011ba0 %d projects but %d project key-map entries", rows, mapped)
		}
		if mapped, rows := fixture.count(t, `SELECT count(*) FROM @.migration_key_map WHERE entity_group='issues'`),
			fixture.count(t, `SELECT count(*) FROM @.issues`); mapped != rows {
			t.Fatalf("SR-379 c:8f011ba0 %d issues but %d issue key-map entries", rows, mapped)
		}
		return nil
	}})
	if !issueSeen || result.Batches != len(groups) {
		t.Fatalf("SR-379 c:8f011ba0 issue batch seen %t, %d batches, %d hooks", issueSeen, result.Batches, len(groups))
	}
	// SR-379 c:8f011ba0 actor aliases, projects, categories, memberships, issues, notes, relationships, monitors, attachments.
	compacted := slices.Compact(slices.Clone(groups))
	if !slices.Equal(compacted, stageOrder) {
		t.Fatalf("SR-379 c:8f011ba0 load order %v, want %v", compacted, stageOrder)
	}
	if fixture.count(t, `SELECT count(*) FROM @.legacy_actor_aliases`) != 2 || fixture.count(t, `SELECT count(*) FROM @.issue_attachments`) != 1 {
		t.Fatal("SR-379 c:8f011ba0 the load did not write actor aliases and attachments")
	}

	// SR-379 c:8f011ba0, EC-3 a history-write failure after the issue write leaves neither.
	failed := provisionImport(t)
	if _, err := failed.load(t, bundle, nil, failingHistory{}, migration.LoadOptions{}); err == nil {
		t.Fatal("SR-379 c:8f011ba0 the injected history failure did not stop the load")
	}
	if got := failed.count(t, `SELECT count(*) FROM @.issues`); got != 0 {
		t.Fatalf("SR-379 c:8f011ba0 %d issues committed without their history", got)
	}
	if got := failed.count(t, `SELECT count(*) FROM @.migration_key_map WHERE entity_group IN ('issues','history')`); got != 0 {
		t.Fatalf("SR-379 c:8f011ba0 %d issue or history key-map entries committed without their rows", got)
	}
	if failed.count(t, `SELECT count(*) FROM @.projects`) != 2 {
		t.Fatal("SR-379 c:8f011ba0 the batches before the failure were not kept")
	}
}

// comparable returns each Go row and key-map entry leaving out the values
// the database assigns and the run column. SR-379 c:aa1561a3
func (f importFixture) comparable(t *testing.T) map[string][]string {
	t.Helper()
	omit := map[string][]string{
		"issue_history": {"id"}, "issue_note_activity": {"id"}, "issue_attachment_activity": {"id"},
		"issue_attachments": {"removal_identity"},
	}
	result := map[string][]string{}
	for _, table := range f.tables(t, false) {
		if table == "schema_migrations" {
			continue
		}
		result[table] = f.rows(t, table, omit[table]...)
	}
	rows, err := f.admin.Query(t.Context(), `SELECT source_instance || ' ' || entity_group || ' ' || source_key || ' ' || payload_sha256 || ' ' ||
		CASE WHEN entity_group = 'history' THEN '' ELSE target_id END FROM `+f.schema+`.migration_key_map ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var entry string
		if err := rows.Scan(&entry); err != nil {
			t.Fatal(err)
		}
		result["migration_key_map"] = append(result["migration_key_map"], entry)
	}
	return result
}

// TestCase b0cefca3-9d2f-46d3-996d-f37f0f5813cb
func TestLoadResumesFromLastCommittedBatch(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	uninterrupted := provisionImport(t)
	full := uninterrupted.mustLoad(t, bundle, migration.LoadOptions{BatchRows: 1})

	resumed := provisionImport(t)
	const stopAfter = 6
	var stoppedAt string
	first, err := resumed.load(t, bundle, nil, nil, migration.LoadOptions{BatchRows: 1, AfterCommit: func(sequence int, group, key string) error {
		if sequence == stopAfter {
			stoppedAt = group + " " + key
			return errors.New("operator interrupt")
		}
		return nil
	}})
	if err == nil || first.Batches != stopAfter {
		t.Fatalf("SR-379 c:aa1561a3 the load did not stop after batch %d: %v", stopAfter, err)
	}
	// SR-379 c:aa1561a3 the committed batches remain.
	if got := resumed.count(t, `SELECT count(*) FROM @.migration_checkpoints`); got != stopAfter {
		t.Fatalf("SR-379 c:aa1561a3 %d checkpoints remain, want %d", got, stopAfter)
	}
	if resumed.count(t, `SELECT count(*) FROM @.migration_key_map`) == 0 {
		t.Fatal("SR-379 c:aa1561a3 the committed batches were lost")
	}
	// SR-379 c:aa1561a3 the next load continues after the last committed checkpoint.
	var resumedGroups []string
	second, err := resumed.load(t, bundle, nil, nil, migration.LoadOptions{BatchRows: 1, AfterCommit: func(_ int, group, key string) error {
		resumedGroups = append(resumedGroups, group+" "+key)
		return nil
	}})
	if err != nil {
		t.Fatalf("SR-379 c:aa1561a3 resume failed: %v", err)
	}
	if second.ResumedFrom != first.RunID || second.Batches != full.Batches-stopAfter || slices.Contains(resumedGroups, stoppedAt) {
		t.Fatalf("SR-379 c:aa1561a3 resume from %q with %d batches (full %d, stopped after %d at %s)",
			second.ResumedFrom, second.Batches, full.Batches, stopAfter, stoppedAt)
	}
	// SR-379 c:aa1561a3 rows and key-map entries equal an uninterrupted load's.
	want, got := uninterrupted.comparable(t), resumed.comparable(t)
	for table := range want {
		if !slices.Equal(want[table], got[table]) {
			t.Fatalf("SR-379 c:aa1561a3 %s differs after resume:\nwant %v\ngot  %v", table, want[table], got[table])
		}
	}
	if len(want["issue_history"]) == 0 || len(want["migration_key_map"]) == 0 {
		t.Fatal("SR-379 c:aa1561a3 the comparison saw no loaded rows")
	}
}

// TestCase 4b3dce78-29f4-402d-9318-f5cc8120b931
func TestLoadRefusesSecondConcurrentWriter(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	paused, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := fixture.load(t, bundle, nil, nil, migration.LoadOptions{BatchRows: 1, AfterCommit: func(sequence int, _, _ string) error {
			if sequence == 1 {
				close(paused)
				<-release
			}
			return nil
		}})
		done <- err
	}()
	select {
	case <-paused:
	case err := <-done:
		t.Fatalf("SR-379 c:1d560463 the first load did not commit a batch and hold the lock: %v", err)
	}
	before := fixture.digests(t)
	migrationRows := func() string {
		var parts []string
		for _, table := range fixture.tables(t, true) {
			parts = append(parts, fmt.Sprint(fixture.count(t, `SELECT count(*) FROM @.`+table)))
		}
		return strings.Join(parts, ",")
	}
	migrationBefore := migrationRows()
	// SR-379 c:1d560463 a second load exits nonzero without writing while the first holds the lock.
	_, err := fixture.load(t, bundle, nil, nil, migration.LoadOptions{})
	if !errors.Is(err, migration.ErrRefused) || !strings.Contains(err.Error(), "lock") {
		close(release)
		<-done
		t.Fatalf("SR-379 c:1d560463 the second load was not refused by the lock: %v", err)
	}
	if after := fixture.digests(t); !maps.Equal(before, after) || migrationRows() != migrationBefore {
		close(release)
		<-done
		t.Fatal("SR-379 c:1d560463 the refused load wrote")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the first load failed: %v", err)
	}
	if _, err := fixture.load(t, bundle, nil, nil, migration.LoadOptions{}); err != nil {
		t.Fatalf("SR-379 c:1d560463 a later load was refused after the lock was released: %v", err)
	}
}

// TestCase e2e0feea-be05-470f-9d45-bda931fa8815
func TestLoadRefusesMismatchedTransformOrSourceInstance(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	fixture.exec(t, `INSERT INTO `+fixture.schema+`.migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at)
		VALUES (gen_random_uuid(), '`+sourceInstance+`', 2, repeat('0', 64), 'completed', now())`)
	before := fixture.digests(t)
	// SR-379 c:6335c328 an earlier run of the same source instance with another transform version refuses the load.
	_, err := fixture.load(t, bundle, nil, nil, migration.LoadOptions{})
	if !errors.Is(err, migration.ErrRefused) || !strings.Contains(err.Error(), "transform version") {
		t.Fatalf("SR-379 c:6335c328 the load was not refused: %v", err)
	}
	if after := fixture.digests(t); !maps.Equal(before, after) {
		t.Fatal("SR-379 c:6335c328 the refused load wrote a domain row")
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.migration_runs`); got != 1 {
		t.Fatalf("SR-379 c:6335c328 the refused load recorded a run (%d runs)", got)
	}
	// A run of another source instance does not refuse it.
	other := provisionImport(t)
	other.exec(t, `INSERT INTO `+other.schema+`.migration_runs (run_id, source_instance, transform_version, manifest_sha256, status, started_at)
		VALUES (gen_random_uuid(), 'another-installation', 2, repeat('0', 64), 'completed', now())`)
	if _, err := other.load(t, bundle, nil, nil, migration.LoadOptions{}); err != nil {
		t.Fatalf("SR-379 c:6335c328 a run of another source instance refused the load: %v", err)
	}
}

// TestCase e81a3470-fbea-4e75-bf70-f18463fcc835
func TestLoadRefusesUnsafeDatabaseRoles(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	before := fixture.digests(t)
	loadAs := func(dsn string) error {
		conn, err := connectImport(t.Context(), dsn, fixture.schema)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		_, err = migration.Load(t.Context(), conn, bundle, fixtureActors, importPorts{}, migration.LoadOptions{Schema: fixture.schema})
		return err
	}
	role := fixture.role
	for _, unsafe := range []struct {
		name, dsn, setup, undo, message string
	}{
		{name: "superuser", dsn: fixture.connection(t, "postgres", fixture.schema), message: "superuser"},
		{name: "schema_owner", dsn: fixture.connection(t, fixture.owner, fixture.schema), message: "own"},
		{name: "role_member", setup: "GRANT " + fixture.group + " TO " + role, undo: "REVOKE " + fixture.group + " FROM " + role, message: "member"},
		{name: "schema_create", setup: "GRANT CREATE ON SCHEMA " + fixture.schema + " TO " + role,
			undo: "REVOKE CREATE ON SCHEMA " + fixture.schema + " FROM " + role, message: "create"},
	} {
		t.Run(unsafe.name, func(t *testing.T) {
			if unsafe.setup != "" {
				fixture.exec(t, unsafe.setup)
				defer fixture.exec(t, unsafe.undo)
			}
			dsn := unsafe.dsn
			if dsn == "" {
				dsn = fixture.importDSN(t)
			}
			// SR-379 c:9f0c415f the load exits nonzero without writing.
			err := loadAs(dsn)
			if !errors.Is(err, migration.ErrRefused) || !strings.Contains(err.Error(), unsafe.message) {
				t.Fatalf("SR-379 c:9f0c415f the %s load was not refused: %v", unsafe.name, err)
			}
			if after := fixture.digests(t); !maps.Equal(before, after) {
				t.Fatal("SR-379 c:9f0c415f the refused load wrote a domain row")
			}
			for _, table := range fixture.tables(t, true) {
				if got := fixture.count(t, `SELECT count(*) FROM @.`+table); got != 0 {
					t.Fatalf("SR-379 c:9f0c415f the refused load wrote %d rows to %s", got, table)
				}
			}
		})
	}
	// SR-379 c:9f0c415f after a load the application starts with a runtime role
	// that has no privilege on the Migration tables.
	if err := loadAs(fixture.importDSN(t)); err != nil {
		t.Fatalf("load as the import role: %v", err)
	}
	fixture.grantRuntime(t)
	migrationTables := fixture.tables(t, true)
	for i := range migrationTables {
		migrationTables[i] = fixture.schema + "." + migrationTables[i]
	}
	fixture.exec(t, "REVOKE ALL ON "+strings.Join(migrationTables, ", ")+" FROM "+fixture.login)
	for _, table := range migrationTables {
		var any bool
		if err := fixture.admin.QueryRow(t.Context(), `SELECT has_table_privilege($1, $2, 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')`,
			fixture.login, table).Scan(&any); err != nil || any {
			t.Fatalf("SR-379 c:9f0c415f the runtime role has a privilege on %s: %v", table, err)
		}
	}
	artifact := buildStartupArtifact(t)
	artifact.checkListener(t, fixture.connection(t, fixture.login, fixture.schema), fixture.schema, "")
}

// TestCase 52bb7123-3d7a-4807-8f3e-95c68388df4d
func TestRepeatLoadKeepsTargetIdentities(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	after := fixture.digests(t)
	exceptions := fixture.rows(t, "migration_exceptions")
	issueID := fixture.rows(t, "issues")
	// SR-380 c:d7d35daa a repeat load writes nothing to the domain tables or the key map.
	repeat := fixture.mustLoad(t, bundle, migration.LoadOptions{})
	if again := fixture.digests(t); !maps.Equal(after, again) {
		t.Fatal("SR-380 c:d7d35daa the repeat load changed a domain table or the key map")
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.migration_runs WHERE run_id=$1 AND status='completed'`, repeat.RunID); got != 1 {
		t.Fatal("SR-380 c:d7d35daa the repeat load did not record its run")
	}
	// SR-380 c:d7d35daa a held row stays held and is recorded once.
	if got := fixture.rows(t, "migration_exceptions"); !slices.Equal(got, exceptions) || len(got) == 0 {
		t.Fatalf("SR-380 c:d7d35daa exceptions changed on repeat: %d before, %d after", len(exceptions), len(got))
	}
	if reason, _ := fixture.exception(t, "issues", "7602"); reason != migration.ReasonUnmappedActor {
		t.Fatalf("SR-380 c:d7d35daa issue 7602 is no longer held: %q", reason)
	}

	// SR-380 c:d7d35daa a later bundle with a changed payload leaves the Go row and records the change.
	source.Exec(t, `UPDATE mantis_bug_table SET summary='Changed after the first load' WHERE id=7601`)
	later := extractBundle(t, source)
	fixture.mustLoad(t, later, migration.LoadOptions{})
	if got := fixture.rows(t, "issues"); !slices.Equal(got, issueID) {
		t.Fatal("SR-380 c:d7d35daa the changed source row updated the Go issue")
	}
	if reason, ok := fixture.exception(t, "issues", "7601"); !ok || reason != migration.ReasonChangedAfterLoad {
		t.Fatalf("SR-380 c:d7d35daa issue 7601 recorded %q", reason)
	}
	report := fixture.report(t, later)
	for _, group := range report.Groups {
		if group.Group == "issues" && (group.Changed != 1 || group.Loaded+group.Held+group.Changed != group.Manifest) {
			t.Fatalf("SR-380 c:d7d35daa issues report %+v", group)
		}
	}
	if fixture.digests(t)["migration_key_map"] != after["migration_key_map"] {
		t.Fatal("SR-380 c:d7d35daa the changed payload rewrote the key map")
	}
}

// TestCase b0361968-8b00-42c2-988e-5a19feb06943
func TestLoadRollsBackBatchOnConflictingTargetRow(t *testing.T) {
	source := legacytest.New(t)
	bundle := extractBundle(t, source)
	for _, conflict := range []struct {
		name, setup, group, key string
	}{
		{name: "legacy_project_number", group: "projects", key: "752",
			setup: `INSERT INTO @.projects (id, name, enabled, is_public, legacy_project_id) VALUES (gen_random_uuid(), 'Existing Go project', true, true, 752)`},
		{name: "project_name", group: "projects", key: "752",
			setup: `INSERT INTO @.projects (id, name, enabled, is_public) VALUES (gen_random_uuid(), 'Synthetic private project', true, true)`},
		{name: "legacy_actor_number", group: "actors", key: "7402",
			setup: `INSERT INTO @.legacy_actor_aliases (legacy_actor_id, actor_id) VALUES (7402, 'someone-else')`},
		{name: "legacy_issue_number", group: "issues", key: "7601",
			setup: `INSERT INTO @.projects (id, name, enabled, is_public) VALUES ('11111111-1111-4111-8111-111111111111', 'Existing Go project', true, true);
				INSERT INTO @.project_categories (id, project_id, name, enabled) VALUES ('22222222-2222-4222-8222-222222222222', '11111111-1111-4111-8111-111111111111', 'Existing Go category', true);
				INSERT INTO @.issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, legacy_issue_id) VALUES ('33333333-3333-4333-8333-333333333333', '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222', 'someone-else', 'Existing Go issue', 'd', '', '', 'new', 'open', 'public', 7601)`},
		{name: "legacy_note_number", group: "notes", key: "7711",
			setup: `INSERT INTO @.projects (id, name, enabled, is_public) VALUES ('11111111-1111-4111-8111-111111111111', 'Existing Go project', true, true);
				INSERT INTO @.project_categories (id, project_id, name, enabled) VALUES ('22222222-2222-4222-8222-222222222222', '11111111-1111-4111-8111-111111111111', 'Existing Go category', true);
				INSERT INTO @.issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES ('33333333-3333-4333-8333-333333333333', '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222', 'someone-else', 'Existing Go issue', 'd', '', '', 'new', 'open', 'public');
				INSERT INTO @.issue_notes (id, issue_id, legacy_note_id, author_id, note, visibility) VALUES ('44444444-4444-4444-8444-444444444444', '33333333-3333-4333-8333-333333333333', 7711, 'someone-else', 'Existing Go note', 'public')`},
	} {
		t.Run(conflict.name, func(t *testing.T) {
			fixture := provisionImport(t)
			fixture.exec(t, strings.ReplaceAll(conflict.setup, "@.", fixture.schema+"."))
			var lastCommitted map[string]string
			var lastSequence int
			_, err := fixture.load(t, bundle, nil, nil, migration.LoadOptions{BatchRows: 1, AfterCommit: func(sequence int, _, _ string) error {
				lastCommitted, lastSequence = fixture.digests(t), sequence
				return nil
			}})
			// SR-380 c:b0d71277 the load exits nonzero with a conflict exception by group and source key.
			if err == nil || !strings.Contains(err.Error(), conflict.key) {
				t.Fatalf("SR-380 c:b0d71277 the conflicting load did not fail naming %s: %v", conflict.key, err)
			}
			if reason, _ := fixture.exception(t, conflict.group, conflict.key); reason != migration.ReasonConflict {
				t.Fatalf("SR-380 c:b0d71277 %s %s exception %q", conflict.group, conflict.key, reason)
			}
			// SR-380 c:b0d71277 the checkpoint stays at the last committed batch with its digests.
			if got := fixture.count(t, `SELECT max(sequence) FROM @.migration_checkpoints`); got != lastSequence {
				t.Fatalf("SR-380 c:b0d71277 checkpoint %d, want %d", got, lastSequence)
			}
			if after := fixture.digests(t); !maps.Equal(after, lastCommitted) {
				t.Fatal("SR-380 c:b0d71277 the rolled-back batch changed a domain table or the key map")
			}
			// SR-380 c:b0d71277 the report counts the other rows of that batch and later batches as not loaded.
			report := fixture.report(t, bundle)
			later := false
			for _, group := range report.Groups {
				if group.Group == conflict.group {
					if group.Held < 1 {
						t.Fatalf("SR-380 c:b0d71277 the conflict row is not counted: %+v", group)
					}
					later = true
					continue
				}
				if later && group.Group != "hierarchy" && group.NotLoaded+group.Held != group.Manifest {
					t.Fatalf("SR-380 c:b0d71277 %s after the conflict counts %+v", group.Group, group)
				}
				if later && group.Group != "hierarchy" && group.Loaded != 0 {
					t.Fatalf("SR-380 c:b0d71277 %s after the conflict counts loaded rows: %+v", group.Group, group)
				}
			}
			if conflict.group == "projects" {
				for _, group := range report.Groups {
					if group.Group == "hierarchy" && group.NotLoaded != 1 {
						t.Fatalf("SR-380 c:b0d71277 the hierarchy row of the conflicting batch counts %+v", group)
					}
				}
			}
		})
	}
}
