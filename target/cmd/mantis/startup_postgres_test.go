package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type startupFixture struct {
	admin  *pgx.Conn
	dsn    string
	schema string
	decoy  string
	owner  string
	login  string
	group  string
}

func provisionStartupFixture(t *testing.T) startupFixture {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN with the disposable PostgreSQL fixture")
	}
	if !regexp.MustCompile(`^postgres(?:ql)?://postgres@127\.0\.0\.1:[0-9]{1,5}/postgres\?sslmode=disable$`).MatchString(dsn) {
		t.Fatal("requires a disposable PostgreSQL connection on loopback")
	}
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "startup_" + hex.EncodeToString(suffix[:])
	fixture := startupFixture{admin: admin, dsn: dsn, schema: schema, decoy: schema + "_decoy", owner: schema + "_owner", login: schema + "_app", group: schema + "_group"}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+fixture.schema+", "+fixture.decoy+" CASCADE; DROP ROLE IF EXISTS "+fixture.login+", "+fixture.owner+", "+fixture.group)
		if err != nil {
			t.Errorf("clean startup fixture: %v", err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Errorf("close startup fixture: %v", err)
		}
	})
	var version int
	if err := admin.QueryRow(t.Context(), "SELECT current_setting('server_version_num')::integer").Scan(&version); err != nil || version/10000 != 16 {
		t.Fatalf("startup fixture requires PostgreSQL 16: %d %v", version, err)
	}
	fixture.exec(t, "CREATE ROLE "+fixture.owner+" LOGIN; CREATE ROLE "+fixture.login+" LOGIN; CREATE ROLE "+fixture.group+"; CREATE SCHEMA "+fixture.schema+" AUTHORIZATION "+fixture.owner+"; CREATE SCHEMA "+fixture.decoy+" AUTHORIZATION "+fixture.owner+"; GRANT USAGE ON SCHEMA "+fixture.schema+", "+fixture.decoy+" TO "+fixture.login)
	return fixture
}

func (f startupFixture) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.admin.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
}

func (f startupFixture) connection(t *testing.T, role, path string) string {
	t.Helper()
	dsn, err := url.Parse(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	dsn.User = url.User(role)
	if path != "" {
		query := dsn.Query()
		query.Set("search_path", path)
		dsn.RawQuery = query.Encode()
	}
	return dsn.String()
}

// grantRuntime applies the documented runtime grants (target/README.md).
func (f startupFixture) grantRuntime(t *testing.T) {
	t.Helper()
	f.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+f.schema+" TO "+f.login)
	f.exec(t, "GRANT INSERT ON "+f.schema+".issues, "+f.schema+".issue_history, "+f.schema+".issue_submission_receipts TO "+f.login)
	f.exec(t, "GRANT INSERT (actor_id, scope, filter), UPDATE (filter) ON "+f.schema+".workspace_working_filters TO "+f.login)
	f.exec(t, "GRANT USAGE ON ALL SEQUENCES IN SCHEMA "+f.schema+" TO "+f.login)
	f.exec(t, "GRANT INSERT, DELETE, UPDATE (last_used_at) ON "+f.schema+".api_tokens TO "+f.login)
}

func (f startupFixture) snapshot(t *testing.T) string {
	t.Helper()
	var relations string
	err := f.admin.QueryRow(t.Context(), `SELECT COALESCE(string_agg(n.nspname || '.' || c.relname, ',' ORDER BY n.nspname,c.relname), '')
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ($1,$2)`, f.schema, f.decoy).Scan(&relations)
	if err != nil {
		t.Fatal(err)
	}
	var ledger bool
	if err := f.admin.QueryRow(t.Context(), `SELECT pg_catalog.to_regclass($1) IS NOT NULL`, f.schema+".schema_migrations").Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if !ledger {
		return relations
	}
	var records string
	if err := f.admin.QueryRow(t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(row_data) ORDER BY version)::text,'') FROM `+f.schema+`.schema_migrations AS row_data`).Scan(&records); err != nil {
		t.Fatal(err)
	}
	return relations + "\n" + records
}

func (f startupFixture) assertTriggerOnly(t *testing.T, table string) {
	t.Helper()
	var trigger, creates, owns bool
	err := f.admin.QueryRow(t.Context(), `SELECT
		pg_catalog.has_table_privilege(role.oid, $3::pg_catalog.regclass, 'TRIGGER'),
		pg_catalog.has_schema_privilege(role.oid, namespace.oid, 'CREATE'),
		namespace.nspowner = role.oid OR EXISTS (
			SELECT 1 FROM pg_catalog.pg_class WHERE relnamespace = namespace.oid AND relowner = role.oid
		)
		FROM pg_catalog.pg_roles role CROSS JOIN pg_catalog.pg_namespace namespace
		WHERE role.rolname = $1 AND namespace.nspname = $2`, f.login, f.schema, table).Scan(&trigger, &creates, &owns)
	if err != nil || !trigger || creates || owns {
		t.Fatalf("expected isolated TRIGGER over-grant: trigger=%t create=%t owns=%t error=%v", trigger, creates, owns, err)
	}
}

type startupArtifact struct {
	binary   string
	cert     string
	key      string
	accounts string
}

func buildStartupArtifact(t *testing.T) startupArtifact {
	t.Helper()
	root := t.TempDir()
	artifact := startupArtifact{
		binary: filepath.Join(root, "mantis"), cert: filepath.Join(root, "localhost.crt"),
		key: filepath.Join(root, "localhost.key"), accounts: filepath.Join(root, "accounts.json"),
	}
	commands := []*exec.Cmd{
		exec.CommandContext(t.Context(), "go", "build", "-o", artifact.binary, "."),
		exec.CommandContext(t.Context(), "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", artifact.key, "-out", artifact.cert),
	}
	for _, command := range commands {
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("build startup fixture: %v: %s", err, output)
		}
	}
	account := exec.CommandContext(t.Context(), "go", "run", "../../tests/browser/testdata/account.go")
	account.Env = append(os.Environ(), "MANTIS_PILOT_BROWSER_PASSWORD=epic-969-fixture-only")
	output, err := account.Output()
	if err != nil || !json.Valid(output) {
		t.Fatalf("build fixture accounts: %v", err)
	}
	if err := os.WriteFile(artifact.accounts, output, 0o600); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func (a startupArtifact) applyMigrations(t *testing.T, f startupFixture) {
	t.Helper()
	command := exec.CommandContext(t.Context(), a.binary, "migrate", "apply")
	command.Env = append(os.Environ(), "MANTIS_MIGRATION_DATABASE_URL="+f.connection(t, f.owner, f.schema), "MANTIS_APPLICATION_SCHEMA="+f.schema)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("apply fixture migrations: %v: %s", err, output)
	}
}

func (a startupArtifact) checkListener(t *testing.T, dsn, schema, refusal string) {
	t.Helper()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, a.binary, "-listen", address, "-authority", address, "-accounts", a.accounts, "-tls-cert", a.cert, "-tls-key", a.key)
	command.Env = append(os.Environ(), "MANTIS_PILOT_DATABASE_URL="+dsn, "MANTIS_APPLICATION_SCHEMA="+schema)
	var log bytes.Buffer
	command.Stdout = &log
	command.Stderr = &log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	defer func() {
		cancel()
		<-done
	}()

	certificate, err := os.ReadFile(a.cert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certificate) {
		t.Fatal("load fixture certificate")
	}
	client := &http.Client{Timeout: 250 * time.Millisecond, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			done <- err
			if refusal == "" || err == nil || !strings.Contains(log.String(), refusal) {
				t.Fatalf("unexpected startup outcome: %v: %s", err, log.String())
			}
			if strings.Contains(log.String(), dsn) {
				t.Fatal("startup refusal exposed connection settings")
			}
			return
		case <-ctx.Done():
			t.Fatal("startup did not accept or refuse before the fixture deadline")
		case <-ticker.C:
			if refusal != "" {
				connection, err := net.DialTimeout("tcp", address, 75*time.Millisecond)
				if err == nil {
					connection.Close()
					t.Fatal("unexpected live HTTPS listener before refusing the database")
				}
				continue
			}
			response, err := client.Get("https://" + address + "/workspace/sign-in")
			if err == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("unexpected HTTPS sign-in status: %d", response.StatusCode)
				}
				return
			}
		}
	}
}

// Epic 969 TestCase 04bda669-0ff2-4f51-818d-99fabf9790a3.
func TestApplicationChecksSchemaBeforeListening(t *testing.T) {
	fixture := provisionStartupFixture(t)
	artifact := buildStartupArtifact(t)
	dsn := fixture.connection(t, fixture.login, fixture.schema)
	assertRefusal := func(t *testing.T, dsn, expected, message string) {
		t.Helper()
		before := fixture.snapshot(t)
		artifact.checkListener(t, dsn, expected, message)
		if after := fixture.snapshot(t); before != after {
			t.Fatal("startup refusal changed the fixture relations or ledger")
		}
	}
	t.Run("empty_schema", func(t *testing.T) {
		assertRefusal(t, dsn, fixture.schema, "migration ledger")
	})
	t.Run("provisioned_schema", func(t *testing.T) {
		artifact.applyMigrations(t, fixture)
		fixture.grantRuntime(t)
		artifact.checkListener(t, dsn, fixture.schema, "")
		t.Run("no_database_pilot", func(t *testing.T) {
			artifact.checkListener(t, "", "", "")
		})
		t.Run("missing_or_wrong_schema_path", func(t *testing.T) {
			assertRefusal(t, dsn, "", "MANTIS_APPLICATION_SCHEMA")
			assertRefusal(t, fixture.connection(t, fixture.login, ""), fixture.schema, "search_path")
			assertRefusal(t, fixture.connection(t, fixture.login, fixture.decoy), fixture.schema, "search_path")
			assertRefusal(t, fixture.connection(t, fixture.login, "missing_fixture,"+fixture.decoy), fixture.schema, "search_path")
			missing := fixture.schema + "_missing"
			assertRefusal(t, fixture.connection(t, fixture.login, missing), missing, "effective PostgreSQL search_path")
		})
		t.Run("schema_owner_and_superuser", func(t *testing.T) {
			assertRefusal(t, fixture.connection(t, fixture.owner, fixture.schema), fixture.schema, "application objects")
			assertRefusal(t, fixture.connection(t, "postgres", fixture.schema), fixture.schema, "dedicated non-superuser login")
		})
		schema, login := fixture.schema, fixture.login
		issues, projects, ledger := schema+".issues", schema+".projects", schema+".schema_migrations"
		for _, test := range []struct {
			name, change, undo, message string
			triggerTable                string
		}{
			{
				name: "missing_store_select", message: "required application stores",
				change: "REVOKE SELECT ON " + issues + " FROM " + login,
				undo:   "GRANT SELECT ON " + issues + " TO " + login,
			},
			{
				name: "public_only_store_select", message: "required application stores",
				change: "REVOKE SELECT ON " + issues + " FROM " + login + "; GRANT SELECT ON " + issues + " TO PUBLIC",
				undo:   "REVOKE SELECT ON " + issues + " FROM PUBLIC; GRANT SELECT ON " + issues + " TO " + login,
			},
			{
				name: "public_only_ledger_select", message: "direct SELECT on the migration ledger",
				change: "REVOKE SELECT ON " + ledger + " FROM " + login + "; GRANT SELECT ON " + ledger + " TO PUBLIC",
				undo:   "REVOKE SELECT ON " + ledger + " FROM PUBLIC; GRANT SELECT ON " + ledger + " TO " + login,
			},
			{
				name: "schema_create", message: "schema CREATE",
				change: "GRANT CREATE ON SCHEMA " + schema + " TO " + login,
				undo:   "REVOKE CREATE ON SCHEMA " + schema + " FROM " + login,
			},
			{
				name: "ledger_write", message: "ledger write",
				change: "GRANT INSERT ON " + ledger + " TO " + login,
				undo:   "REVOKE INSERT ON " + ledger + " FROM " + login,
			},
			{
				name: "public_ledger_column_write", message: "ledger write",
				change: "GRANT UPDATE (checksum) ON " + ledger + " TO PUBLIC",
				undo:   "REVOKE UPDATE (checksum) ON " + ledger + " FROM PUBLIC",
			},
			{
				name: "role_membership", message: "role membership",
				change: "GRANT " + fixture.group + " TO " + login,
				undo:   "REVOKE " + fixture.group + " FROM " + login,
			},
			{
				name: "table_ownership", message: "application objects",
				change: "ALTER TABLE " + projects + " OWNER TO " + login,
				undo:   "ALTER TABLE " + projects + " OWNER TO " + fixture.owner + "; GRANT SELECT ON " + projects + " TO " + login,
			},
			{
				name: "table_trigger", message: "TRIGGER", triggerTable: issues,
				change: "GRANT TRIGGER ON " + issues + " TO " + login,
				undo:   "REVOKE TRIGGER ON " + issues + " FROM " + login,
			},
			{
				name: "public_table_trigger", message: "TRIGGER", triggerTable: ledger,
				change: "GRANT TRIGGER ON " + ledger + " TO PUBLIC",
				undo:   "REVOKE TRIGGER ON " + ledger + " FROM PUBLIC",
			},
		} {
			t.Run(test.name, func(t *testing.T) {
				fixture.exec(t, test.change)
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if _, err := fixture.admin.Exec(ctx, test.undo); err != nil {
						t.Errorf("undo fixture grant: %v", err)
					}
				})
				if test.triggerTable != "" {
					fixture.assertTriggerOnly(t, test.triggerTable)
				}
				assertRefusal(t, dsn, fixture.schema, test.message)
			})
		}
		t.Run("mismatched_ledger", func(t *testing.T) {
			fixture.exec(t, "UPDATE "+fixture.schema+".schema_migrations SET checksum=repeat('0',64) WHERE version=1")
			assertRefusal(t, dsn, fixture.schema, "migration ledger")
		})
	})
}

// TestCase cb1aaa1c-0644-4c5c-aae4-e069c9fcdaf1
func TestApplicationRequiresTokenStoreGrant(t *testing.T) {
	fixture := provisionStartupFixture(t)
	artifact := buildStartupArtifact(t)
	dsn := fixture.connection(t, fixture.login, fixture.schema)
	artifact.applyMigrations(t, fixture)
	fixture.grantRuntime(t)
	// SR-351-0 c:13d5366f the application starts with the documented runtime grants.
	artifact.checkListener(t, dsn, fixture.schema, "")
	// SR-351-0 c:13d5366f it refuses to start when the runtime role lacks SELECT on the token store.
	fixture.exec(t, "REVOKE SELECT ON "+fixture.schema+".api_tokens FROM "+fixture.login)
	before := fixture.snapshot(t)
	artifact.checkListener(t, dsn, fixture.schema, "required application stores")
	if after := fixture.snapshot(t); before != after {
		t.Fatal("startup refusal changed the fixture relations or ledger")
	}
	fixture.exec(t, "GRANT SELECT ON "+fixture.schema+".api_tokens TO PUBLIC")
	artifact.checkListener(t, dsn, fixture.schema, "required application stores")
}
