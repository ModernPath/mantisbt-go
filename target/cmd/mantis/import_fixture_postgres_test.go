package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacy"
	"mantisbtmodern.local/pilot/internal/migration/legacytest"
	"mantisbtmodern.local/pilot/internal/operations"
)

// Epic 974 import test support.

const sourceInstance = "synthetic-mantis-epic-974"

type importFixture struct {
	startupFixture
	role string
}

// provisionImport applies the packaged migrations to a fresh schema and
// creates the import login with the grants documented in target/README.md.
func provisionImport(t *testing.T) importFixture {
	t.Helper()
	fixture := importFixture{startupFixture: provisionStartupFixture(t)}
	if err := operations.RunMigration(t.Context(), io.Discard, "apply", fixture.connection(t, fixture.owner, fixture.schema), fixture.schema); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	fixture.role = fixture.schema + "_import"
	fixture.exec(t, "CREATE ROLE "+fixture.role+" LOGIN")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := fixture.admin.Exec(ctx, "DROP OWNED BY "+fixture.role+"; DROP ROLE "+fixture.role); err != nil {
			t.Errorf("drop import role: %v", err)
		}
	})
	fixture.grantImport(t)
	return fixture
}

// grantImport applies the import role grants of target/README.md.
func (f importFixture) grantImport(t *testing.T) {
	t.Helper()
	s := f.schema + "."
	loaded := []string{"legacy_actor_aliases", "projects", "project_categories", "project_members", "issues",
		"issue_history", "issue_notes", "issue_note_activity", "issue_relationships", "issue_monitors",
		"issue_attachments", "issue_attachment_activity", "issue_attachment_source_aliases"}
	for i := range loaded {
		loaded[i] = s + loaded[i]
	}
	f.exec(t, "GRANT USAGE ON SCHEMA "+f.schema+" TO "+f.role)
	f.exec(t, "GRANT SELECT, INSERT ON "+strings.Join(loaded, ", ")+" TO "+f.role)
	f.exec(t, "GRANT USAGE ON SEQUENCE "+s+"issue_history_id_seq, "+s+"issue_note_activity_id_seq, "+s+"issue_attachment_activity_id_seq TO "+f.role)
	f.exec(t, "GRANT SELECT, INSERT, UPDATE ON "+s+"migration_runs, "+s+"migration_checkpoints TO "+f.role)
	f.exec(t, "GRANT SELECT, INSERT ON "+s+"migration_key_map, "+s+"migration_exceptions TO "+f.role)
}

func (f importFixture) importDSN(t *testing.T) string { return f.connection(t, f.role, f.schema) }

func extractBundle(t *testing.T, source legacytest.Source, projects ...int64) migration.Bundle {
	t.Helper()
	if len(projects) == 0 {
		projects = []int64{751, 752}
	}
	out := filepath.Join(t.TempDir(), "bundle")
	bundle, err := importExtract(t.Context(), source.Reader, legacy.Options{SourceInstance: sourceInstance, Projects: projects, Out: out})
	if err != nil {
		t.Fatalf("extract the legacy fixture: %v", err)
	}
	verified, err := migration.ReadBundle(out)
	if err != nil {
		t.Fatalf("read the extracted bundle: %v", err)
	}
	if bundle.ManifestSHA256 != verified.ManifestSHA256 {
		t.Fatal("extracted and read bundle manifests differ")
	}
	return verified
}

// rebundle writes a consistent bundle with changed rows, as a later or
// differently selected extraction would.
func rebundle(t *testing.T, bundle migration.Bundle, change func(rows map[string][]migration.Row)) migration.Bundle {
	t.Helper()
	rows := map[string][]migration.Row{}
	for group, staged := range bundle.Rows {
		for _, row := range staged {
			copied := migration.Row{}
			for k, v := range row.Row {
				copied[k] = v
			}
			rows[group] = append(rows[group], copied)
		}
	}
	change(rows)
	files := map[string][]byte{}
	for _, attachment := range bundle.Manifest.Attachments {
		content, err := os.ReadFile(migration.AttachmentPath(bundle.Dir, attachment.Key))
		if err != nil {
			t.Fatal(err)
		}
		files[attachment.Key] = content
	}
	out := filepath.Join(t.TempDir(), "rebundle")
	if _, err := migration.WriteBundle(out, bundle.Manifest, rows, files, "2026-12-07T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	result, err := migration.ReadBundle(out)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

var fixtureActors = migration.ActorMap{7401: "actor-7401", 7402: "actor-7402", 7404: "actor-7404", 7405: "actor-7405", 7406: "actor-7406"}

func (f importFixture) load(t *testing.T, bundle migration.Bundle, actors migration.ActorMap, ports migration.Ports, options migration.LoadOptions) (migration.LoadResult, error) {
	t.Helper()
	conn, err := connectImport(t.Context(), f.importDSN(t), f.schema)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if ports == nil {
		ports = importPorts{}
	}
	if actors == nil {
		actors = fixtureActors
	}
	options.Schema = f.schema
	return migration.Load(t.Context(), conn, bundle, actors, ports, options)
}

func (f importFixture) mustLoad(t *testing.T, bundle migration.Bundle, options migration.LoadOptions) migration.LoadResult {
	t.Helper()
	result, err := f.load(t, bundle, nil, nil, options)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return result
}

func (f importFixture) report(t *testing.T, bundle migration.Bundle) migration.Report {
	t.Helper()
	conn, err := connectImport(t.Context(), f.importDSN(t), f.schema)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	report, err := migration.BuildReport(t.Context(), conn, bundle.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func (f importFixture) tables(t *testing.T, migrationTables bool) []string {
	t.Helper()
	rows, err := f.admin.Query(t.Context(), `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname=$1 ORDER BY tablename`, f.schema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(name, "migration_") == migrationTables {
			result = append(result, name)
		}
	}
	return result
}

// digests returns the content digest of each domain table (every table
// other than the migration_ tables) and of the key map.
func (f importFixture) digests(t *testing.T) map[string]string {
	t.Helper()
	result := map[string]string{}
	for _, table := range append(f.tables(t, false), "migration_key_map") {
		var digest string
		if err := f.admin.QueryRow(t.Context(), `SELECT md5(COALESCE(string_agg(row_data::text, E'\n' ORDER BY row_data::text), ''))
			FROM `+f.schema+`.`+table+` AS row_data`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		result[table] = digest
	}
	return result
}

// rows returns a table's rows as JSON, leaving out the named columns.
func (f importFixture) rows(t *testing.T, table string, omit ...string) []string {
	t.Helper()
	expression := "to_jsonb(row_data)"
	for _, column := range omit {
		expression += " - '" + column + "'"
	}
	rows, err := f.admin.Query(t.Context(), `SELECT (`+expression+`)::text AS item FROM `+f.schema+`.`+table+` AS row_data ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var item string
		if err := rows.Scan(&item); err != nil {
			t.Fatal(err)
		}
		result = append(result, item)
	}
	return result
}

func (f importFixture) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var count int
	if err := f.admin.QueryRow(t.Context(), strings.ReplaceAll(sql, "@.", f.schema+"."), args...).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return count
}

func (f importFixture) exception(t *testing.T, group, key string) (string, bool) {
	t.Helper()
	var reason string
	err := f.admin.QueryRow(t.Context(), `SELECT string_agg(reason, ',' ORDER BY reason) FROM `+f.schema+`.migration_exceptions
		WHERE source_instance=$1 AND entity_group=$2 AND source_key=$3 HAVING count(*) > 0`, sourceInstance, group, key).Scan(&reason)
	if err == pgx.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return reason, true
}

func (f importFixture) mapped(t *testing.T, group, key string) bool {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM @.migration_key_map WHERE source_instance=$1 AND entity_group=$2 AND source_key=$3`, sourceInstance, group, key) == 1
}

// assertCountsAddUp checks loaded + held + changed after load = manifest.
func assertCountsAddUp(t *testing.T, report migration.Report, manifest migration.Manifest) {
	t.Helper()
	for _, group := range report.Groups {
		if group.Manifest != manifest.Groups[group.Group].Count || group.NotLoaded != 0 ||
			group.Loaded+group.Held+group.Changed != group.Manifest {
			t.Fatalf("SR-381 c:5011001a %s counts do not add up to the manifest: %+v", group.Group, group)
		}
	}
}

func writeActorMap(t *testing.T, actors migration.ActorMap) string {
	t.Helper()
	raw := map[string]string{}
	for id, actor := range actors {
		raw[fmt.Sprint(id)] = actor
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "actors.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func buildImportBinary(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "mantis")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build mantis: %v: %s", err, output)
	}
	return binary
}

// runCommand runs the artifact with environment additions and returns its
// exit status, standard output and standard error.
func runCommand(t *testing.T, binary string, env []string, args ...string) (int, string, string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), binary, args...)
	command.Env = append(os.Environ(), env...)
	var stdout, stderr strings.Builder
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	status := 0
	if exit, ok := err.(*exec.ExitError); ok {
		status = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v", args, err)
	}
	return status, stdout.String(), stderr.String()
}

// Legacy seed helpers for transform and hold cases.

func legacyActors(ids ...int) string {
	var sql strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&sql, "INSERT INTO mantis_user_table (id, username, realname, email, password, cookie_string, enabled, access_level) VALUES (%d, 'epic974_%d', '', '', '', 'cookie-974-%d', true, 25);\n", id, id, id)
	}
	return sql.String()
}

func legacyProject(id int, name string, enabled bool, viewState int, inheritGlobal bool) string {
	return fmt.Sprintf("INSERT INTO mantis_project_table (id, name, enabled, view_state, description, inherit_global) VALUES (%d, '%s', %t, %d, '', %t);\n",
		id, name, enabled, viewState, inheritGlobal)
}

type issueSeed struct {
	id, project, reporter, handler, category, status, resolution, view int
}

func legacyIssue(i issueSeed) string {
	return fmt.Sprintf(`INSERT INTO mantis_bug_text_table (id, description, steps_to_reproduce, additional_information)
	VALUES (%[1]d, 'Body %[1]d', 'Steps %[1]d', 'Info %[1]d');
INSERT INTO mantis_bug_table (id, project_id, reporter_id, handler_id, bug_text_id, category_id, summary, status, resolution,
	view_state, severity, priority, reproducibility, projection, date_submitted, last_updated, build, version, fixed_in_version,
	target_version, platform, os, os_build, sticky)
	VALUES (%[1]d, %[2]d, %[3]d, %[4]d, %[1]d, %[5]d, 'Issue %[1]d', %[6]d, %[7]d, %[8]d, 70, 40, 30, 20, 1735700000 + %[1]d,
	1735703600 + %[1]d, 'b%[1]d', 'v%[1]d', 'f%[1]d', 't%[1]d', 'p%[1]d', 'o%[1]d', 'ob%[1]d', true);
`, i.id, i.project, i.reporter, i.handler, i.category, i.status, i.resolution, i.view)
}

func legacyNote(id, issue, reporter, viewState int) string {
	return fmt.Sprintf(`INSERT INTO mantis_bugnote_text_table (id, note) VALUES (%[1]d, 'Note %[1]d');
INSERT INTO mantis_bugnote_table (id, bug_id, reporter_id, bugnote_text_id, view_state, date_submitted, last_modified)
	VALUES (%[1]d, %[2]d, %[3]d, %[1]d, %[4]d, 1735710000 + %[1]d, 1735710000 + %[1]d);
`, id, issue, reporter, viewState)
}

func legacyHistory(id, issue, user, kind int, field, oldValue, newValue string) string {
	return fmt.Sprintf("INSERT INTO mantis_bug_history_table (id, user_id, bug_id, field_name, old_value, new_value, type, date_modified) VALUES (%d, %d, %d, '%s', '%s', '%s', %d, %d);\n",
		id, user, issue, field, oldValue, newValue, kind, 1735720000+id)
}
