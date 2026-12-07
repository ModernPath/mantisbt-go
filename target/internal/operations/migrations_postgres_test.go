package operations

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/migrations"
)

type migrationFixture struct {
	ctx          context.Context
	admin        *pgx.Conn
	schema       string
	ownerDSN     string
	runtimeDSN   string
	owner        string
	quotedSchema string
}

func migrationTestDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN pointing to disposable PostgreSQL")
	}
	return dsn
}

func newMigrationFixture(t *testing.T) migrationFixture {
	t.Helper()
	dsn := migrationTestDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("could not connect to disposable PostgreSQL")
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migration_test_" + hex.EncodeToString(nonce[:])
	owner, runtime := schema+"_owner", schema+"_app"
	quoted := pgx.Identifier{schema}.Sanitize()
	qOwner := pgx.Identifier{owner}.Sanitize()
	qRuntime := pgx.Identifier{runtime}.Sanitize()
	t.Cleanup(func() {
		admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+quoted+" CASCADE; DROP ROLE IF EXISTS "+qRuntime+"; DROP ROLE IF EXISTS "+qOwner, pgx.QueryExecModeSimpleProtocol)
	})
	for _, stmt := range []string{
		"CREATE ROLE " + qOwner + " LOGIN",
		"CREATE ROLE " + qRuntime + " LOGIN",
		"CREATE SCHEMA " + quoted + " AUTHORIZATION " + qOwner,
		"GRANT USAGE ON SCHEMA " + quoted + " TO " + qRuntime,
	} {
		if _, err := admin.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	base, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid disposable PostgreSQL URL")
	}
	base.User = url.User(owner)
	query := base.Query()
	query.Set("search_path", schema)
	base.RawQuery = query.Encode()
	ownerDSN := base.String()
	base.User = url.User(runtime)
	return migrationFixture{ctx: ctx, admin: admin, schema: schema, ownerDSN: ownerDSN,
		runtimeDSN: base.String(), owner: owner, quotedSchema: quoted}
}

func (f migrationFixture) migration(t *testing.T, command, dsn string) (migrationReport, error) {
	t.Helper()
	var output bytes.Buffer
	err := RunMigration(f.ctx, &output, command, dsn, f.schema)
	var report migrationReport
	if output.Len() > 0 {
		if parseErr := json.Unmarshal(output.Bytes(), &report); parseErr != nil {
			t.Fatal(parseErr)
		}
	}
	return report, err
}

func (f migrationFixture) relations(t *testing.T) []string {
	t.Helper()
	rows, err := f.admin.Query(f.ctx, `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname=$1 ORDER BY tablename`, f.schema)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func (f migrationFixture) ownerConnection(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(f.ctx, f.ownerDSN)
	if err != nil {
		t.Fatal("could not connect to configured migration schema")
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func buildMigrationArtifact(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "mantis")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/mantis")
	command.Dir = "../.."
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build deployment artifact: %v\n%s", err, output)
	}
	return binary
}

func TestPackagedMigrationFreshInstall(t *testing.T) {
	migrationTestDSN(t)
	// The fixture deadline measures database work, including the two CLI calls.
	binary := buildMigrationArtifact(t)
	f := newMigrationFixture(t)
	invoke := func(mode string) migrationReport {
		t.Helper()
		command := exec.CommandContext(f.ctx, binary, "migrate", mode)
		command.Env = append(os.Environ(), "MANTIS_MIGRATION_DATABASE_URL="+f.ownerDSN, "MANTIS_APPLICATION_SCHEMA="+f.schema)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("migrate %s command: %v; %s", mode, err, output)
		}
		var report migrationReport
		if err := json.Unmarshal(output, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	plan := invoke("plan")
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	if plan.Mode != "plan" || plan.InitialVersion != 0 || plan.Committed != 0 || plan.PackagedVersion != len(packaged.Steps) || len(plan.Pending) != len(packaged.Steps) || len(plan.Applied) != 0 || len(f.relations(t)) != 0 {
		t.Fatalf("unexpected fresh-schema plan: %+v", plan)
	}
	for index, step := range plan.Pending {
		if expected := packaged.Steps[index]; step.Version != expected.Version || step.Name != expected.Name || step.Checksum != expected.Checksum || step.SQL != "" {
			t.Fatalf("wrong planned version, name or digest: %+v", step)
		}
	}
	applied := invoke("apply")
	if applied.InitialVersion != 0 || applied.Committed != len(packaged.Steps) || len(applied.Applied) != len(packaged.Steps) {
		t.Fatalf("unexpected fresh installation: %+v", applied)
	}
	verify := f.ownerConnection(t)
	tx, err := verify.BeginTx(f.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := CheckMigrationLedger(f.ctx, tx); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationRoleAndSchemaPreflight(t *testing.T) {
	f := newMigrationFixture(t)
	decoy := f.schema + "_decoy"
	quotedDecoy := pgx.Identifier{decoy}.Sanitize()
	if _, err := f.admin.Exec(f.ctx, "CREATE SCHEMA "+quotedDecoy+" AUTHORIZATION "+pgx.Identifier{f.owner}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.admin.Exec(context.Background(), "DROP SCHEMA "+quotedDecoy+" CASCADE") })
	parsed, err := url.Parse(f.ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	urlWith := func(path string) string {
		copy := *parsed
		values := copy.Query()
		values.Del("search_path")
		if path != "" {
			values.Set("search_path", path)
		}
		copy.RawQuery = values.Encode()
		return copy.String()
	}
	unreachable := *parsed
	unknownSocket := unreachable.Query()
	unknownSocket.Set("host", t.TempDir())
	unreachable.RawQuery = unknownSocket.Encode()
	for _, sample := range []struct{ name, dsn, message string }{
		{"unset configuration", "", "MANTIS_MIGRATION_DATABASE_URL"},
		{"unreachable database", unreachable.String(), "unable to connect"},
		{"implicit path", urlWith(""), "search_path"},
		{"owned wrong schema", urlWith(decoy), "search_path"},
		{"fallback path", urlWith("missing_schema," + decoy), "search_path"},
		{"runtime role", f.runtimeDSN, "role must be"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			if _, err := f.migration(t, "apply", sample.dsn); err == nil || !strings.Contains(err.Error(), sample.message) {
				t.Fatalf("expected %q refusal, got %v", sample.message, err)
			}
		})
	}
	if got := f.relations(t); len(got) != 0 {
		t.Fatalf("preflight wrote application relations: %v", got)
	}
	var count int
	if err := f.admin.QueryRow(f.ctx, `SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname=$1`, decoy).Scan(&count); err != nil || count != 0 {
		t.Fatalf("preflight wrote decoy relations: count=%d, error=%v", count, err)
	}
}

func TestPackagedMigrationResumesFailedUpgrade(t *testing.T) {
	f := newMigrationFixture(t)
	conn := f.ownerConnection(t)
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyMigrationStep(f.ctx, conn, packaged.LedgerSQL, packaged.Steps[0]); err != nil {
		t.Fatal(err)
	}
	const reportID = "0c69e7fe-011c-4da9-be54-cd5d999ec157"
	for _, stmt := range []string{
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES ($1, $1, $1, 'fixture', 'Original issue', '', '', '', 'new', 'open', 'public')`,
		`INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1, 'fixture', 'created')`,
		`INSERT INTO issue_submission_receipts (actor_id, project_id, submission_key, fingerprint, issue_id) VALUES ('fixture', $1, 'first', '\x00', $1)`,
	} {
		if _, err := conn.Exec(f.ctx, stmt, reportID); err != nil {
			t.Fatal(err)
		}
	}
	blocked, err := conn.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Rollback(context.Background())
	if _, err := blocked.Exec(f.ctx, `LOCK TABLE issues IN ACCESS SHARE MODE`); err != nil {
		t.Fatal(err)
	}
	failed, err := f.migration(t, "apply", f.ownerDSN+"&lock_timeout=1000")
	if err == nil || !strings.Contains(err.Error(), "migration 5") || failed.InitialVersion != 1 || failed.Committed != 4 || len(failed.Applied) != 3 || failed.Failure == "" {
		t.Fatalf("expected step 5 to fail after four committed versions: report=%+v, error=%v", failed, err)
	}
	if err := blocked.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	remaining, err := f.migration(t, "apply", f.ownerDSN)
	if err != nil || remaining.InitialVersion != 4 || remaining.Committed != len(packaged.Steps) || remaining.Applied[0].Version != 5 {
		t.Fatalf("upgrade did not resume at the failed step: report=%+v, error=%v", remaining, err)
	}
	immediate, err := f.migration(t, "apply", f.ownerDSN)
	if err != nil || len(immediate.Pending) != 0 || len(immediate.Applied) != 0 {
		t.Fatalf("repeat applied pending changes: report=%+v, error=%v", immediate, err)
	}
	var description, event, receipt string
	if err := conn.QueryRow(f.ctx, `SELECT i.summary, h.event_type, r.submission_key FROM issues i JOIN issue_history h ON i.id=h.issue_id JOIN issue_submission_receipts r ON i.id=r.issue_id WHERE i.id=$1`, reportID).Scan(&description, &event, &receipt); err != nil || description != "Original issue" || event != "created" || receipt != "first" {
		t.Fatalf("existing issue, activity or receipt changed: %q, %q, %q (%v)", description, event, receipt, err)
	}
}

func TestMigrationFirstStepFailureLeavesEmptySchema(t *testing.T) {
	f := newMigrationFixture(t)
	conn := f.ownerConnection(t)
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	broken := packaged.Steps[0]
	broken.SQL += "\nSELECT 1 / 0;"
	if err := applyMigrationStep(f.ctx, conn, packaged.LedgerSQL, broken); err == nil {
		t.Fatal("the failed step was committed")
	}
	if got := f.relations(t); len(got) != 0 {
		t.Fatalf("first-step failure left relations: %v", got)
	}
}

func TestMigrationLedgerMismatchIsReadOnly(t *testing.T) {
	for _, control := range []struct{ name, mutation, expected string }{
		{"unledgered", `DROP TABLE schema_migrations`, "no migration ledger"},
		{"gap", `DELETE FROM schema_migrations WHERE version=2`, "outside the packaged migration sequence"},
		{"future", `INSERT INTO schema_migrations VALUES (9999, 'future', 'digest')`, "outside the packaged migration sequence"},
		{"wrong name", `UPDATE schema_migrations SET name='different' WHERE version=1`, "checksum or filename"},
		{"wrong digest", `UPDATE schema_migrations SET checksum='different' WHERE version=1`, "checksum or filename"},
	} {
		t.Run(control.name, func(t *testing.T) {
			f := newMigrationFixture(t)
			if _, err := f.migration(t, "apply", f.ownerDSN); err != nil {
				t.Fatal(err)
			}
			conn := f.ownerConnection(t)
			if _, err := conn.Exec(f.ctx, control.mutation); err != nil {
				t.Fatal(err)
			}
			before := f.relations(t)
			ledgerState := func() string {
				t.Helper()
				if control.name == "unledgered" {
					return "unledgered"
				}
				var state string
				const sql = `SELECT COALESCE(jsonb_agg(to_jsonb(entry) ORDER BY entry.version), '[]'::jsonb)::text FROM schema_migrations entry`
				if err := conn.QueryRow(f.ctx, sql).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			priorLedger := ledgerState()
			for _, command := range []string{"plan", "apply"} {
				if _, err := f.migration(t, command, f.ownerDSN); err == nil || !strings.Contains(err.Error(), control.expected) {
					t.Fatalf("migrate %s expected %q, got %v", command, control.expected, err)
				}
			}
			if after := f.relations(t); !reflect.DeepEqual(before, after) {
				t.Fatalf("invalid ledger changed relation catalog: %v -> %v", before, after)
			}
			if ledgerState() != priorLedger {
				t.Fatal("refused operation modified the migration ledger")
			}
		})
	}
}

func TestMigrationApplicationsSerialize(t *testing.T) {
	f := newMigrationFixture(t)
	conn := f.ownerConnection(t)
	if _, err := conn.Exec(f.ctx, `SELECT pg_catalog.pg_advisory_lock(`+migrationLock+`)`); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), `SELECT pg_catalog.pg_advisory_unlock(`+migrationLock+`)`)
	type result struct {
		report migrationReport
		err    error
	}
	results := make(chan result, 2)
	applicationName := f.schema + "_waiting"
	for range 2 {
		go func() {
			var out bytes.Buffer
			err := RunMigration(f.ctx, &out, "apply", f.ownerDSN+"&application_name="+applicationName, f.schema)
			var report migrationReport
			if err == nil {
				err = json.Unmarshal(out.Bytes(), &report)
			}
			results <- result{report, err}
		}()
	}
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		var count int
		if err := f.admin.QueryRow(f.ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock' AND wait_event='advisory'`, applicationName).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count == 2 {
			break
		}
		select {
		case result := <-results:
			t.Fatalf("migration did not wait for the fixture lock: %+v", result)
		case <-f.ctx.Done():
			t.Fatal("both applications did not reach the lock")
		case <-poll.C:
		}
	}
	if _, err := conn.Exec(f.ctx, `SELECT pg_catalog.pg_advisory_unlock(`+migrationLock+`)`); err != nil {
		t.Fatal(err)
	}
	var installed, rechecked int
	for range 2 {
		select {
		case result := <-results:
			if result.err != nil || !result.report.WaitedForLock || result.report.Committed != result.report.PackagedVersion {
				t.Fatalf("unserialized migration result: %+v", result)
			}
			if len(result.report.Applied) == result.report.PackagedVersion && result.report.InitialVersion == 0 {
				installed++
			} else if len(result.report.Applied) == 0 && result.report.InitialVersion == result.report.PackagedVersion {
				rechecked++
			} else {
				t.Fatalf("unexpected application after waiting: %+v", result.report)
			}
		case <-f.ctx.Done():
			t.Fatal(fmt.Errorf("application did not complete: %w", f.ctx.Err()))
		}
	}
	if installed != 1 || rechecked != 1 {
		t.Fatalf("want one install and one ledger reread, got %d and %d", installed, rechecked)
	}
}
