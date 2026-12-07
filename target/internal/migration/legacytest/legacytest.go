// Package legacytest provisions disposable legacy MantisBT databases at
// schema version 215 for Epic 974 tests. It is test support only.
package legacytest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Dir is the Migration test data directory.
func Dir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "testdata")
}

// Source is one disposable legacy database cloned from the fixture template.
type Source struct {
	Name string
	// Reader is the extraction login, with SELECT only on what it reads.
	Reader string
	admin  string
}

var (
	once      sync.Once
	template  string
	reader    string
	setupErr  error
	suffixLen = 6
)

// AdminDSN returns the disposable PostgreSQL administrator connection, or
// skips the test without one.
func AdminDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN with the disposable PostgreSQL fixture")
	}
	if !regexp.MustCompile(`^postgres(?:ql)?://postgres@127\.0\.0\.1:[0-9]{1,5}/postgres\?sslmode=disable$`).MatchString(dsn) {
		t.Fatal("requires a disposable PostgreSQL connection on loopback")
	}
	return dsn
}

// DSN returns a connection string for role on database.
func DSN(admin, role, database string) string {
	parsed, _ := url.Parse(admin)
	parsed.User = url.User(role)
	parsed.Path = "/" + database
	return parsed.String()
}

func suffix() string {
	var raw [8]byte
	rand.Read(raw[:])
	return hex.EncodeToString(raw[:])[:suffixLen*2]
}

// CheckFixtureCopies confirms the fixture copies match their recorded SHA-256.
func CheckFixtureCopies() error {
	sums, err := os.ReadFile(filepath.Join(Dir(), "fixture.sha256"))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return fmt.Errorf("bad checksum line %q", line)
		}
		content, err := os.ReadFile(filepath.Join(Dir(), fields[1]))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != fields[0] {
			return fmt.Errorf("%s does not match its recorded SHA-256", fields[1])
		}
	}
	return nil
}

func read(name string) string {
	content, err := os.ReadFile(filepath.Join(Dir(), name))
	if err != nil {
		panic(err)
	}
	return string(content)
}

// buildTemplate installs the schema dump, the installer rows and the
// unchanged fixture seeds once per test process.
func buildTemplate(admin string) (string, string, error) {
	if err := CheckFixtureCopies(); err != nil {
		return "", "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	name := "legacy215_" + suffix()
	role := name + "_reader"
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", "", err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", "", err
	}
	// Roles are cluster-wide: the fixture's reader and the installer login
	// are created once and reused by every template.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(974)`); err != nil {
		return "", "", err
	}
	_, err = conn.Exec(ctx, `DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='mantis_ci') THEN CREATE ROLE mantis_ci NOLOGIN; END IF;
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='fixture_inventory_reader') THEN CREATE ROLE fixture_inventory_reader NOLOGIN; END IF;
		END $$; CREATE ROLE `+role+` LOGIN`)
	conn.Exec(ctx, `SELECT pg_advisory_unlock(974)`)
	if err != nil {
		return "", "", err
	}
	legacy, err := pgx.Connect(ctx, DSN(admin, "postgres", name))
	if err != nil {
		return "", "", err
	}
	defer legacy.Close(ctx)
	fixture := strings.Replace(read("fixture.sql"), "CREATE ROLE fixture_inventory_reader NOLOGIN;\n", "", 1)
	for _, script := range []string{
		read("legacy_schema_215.sql"),
		"SET search_path TO public",
		read("legacy_install_rows.sql"),
		fixture,
		read("fixture_attachments.sql"),
		`GRANT USAGE ON SCHEMA public TO ` + role + `;
		GRANT SELECT ON mantis_config_table, mantis_project_table, mantis_project_hierarchy_table,
			mantis_project_user_list_table, mantis_category_table, mantis_bug_table, mantis_bug_text_table,
			mantis_bugnote_table, mantis_bugnote_text_table, mantis_bug_history_table,
			mantis_bug_relationship_table, mantis_bug_monitor_table, mantis_bug_file_table TO ` + role + `;
		GRANT SELECT (id, username, enabled, access_level) ON mantis_user_table TO ` + role,
	} {
		if _, err := legacy.Exec(ctx, script); err != nil {
			return "", "", fmt.Errorf("install legacy template: %w", err)
		}
	}
	return name, role, nil
}

// New clones a legacy database from the fixture template and runs the
// test's extra seed SQL in it as the administrator.
func New(t testing.TB, seed ...string) Source {
	t.Helper()
	admin := AdminDSN(t)
	once.Do(func() { template, reader, setupErr = buildTemplate(admin) })
	if setupErr != nil {
		t.Fatalf("legacy template: %v", setupErr)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	name := template + "_" + suffix()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatal(err)
	}
	source := Source{Name: name, Reader: DSN(admin, reader, name), admin: DSN(admin, "postgres", name)}
	t.Cleanup(func() {
		cleanup, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Errorf("drop legacy database: %v", err)
			return
		}
		defer cleanup.Close(context.Background())
		if _, err := cleanup.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop legacy database: %v", err)
		}
	})
	for _, sql := range seed {
		source.Exec(t, sql)
	}
	return source
}

// Exec runs SQL in the legacy database as the administrator.
func (s Source) Exec(t testing.TB, sql string) {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), s.admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("legacy seed: %v", err)
	}
}

// Admin returns an administrator connection string to the legacy database.
func (s Source) Admin() string { return s.admin }

// ReaderRole returns the extraction login's role name.
func (s Source) ReaderRole() string { return reader }
