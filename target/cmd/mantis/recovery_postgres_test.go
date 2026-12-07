package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
	"mantisbtmodern.local/pilot/internal/operations"
	"mantisbtmodern.local/pilot/migrations"
)

// Synthetic rehearsal data (Epic 971). Every text value is distinctive so the
// content scans can find it.
const (
	recoveryProject      = "97100000-0000-4000-8000-000000000001"
	recoveryCategory     = "97100000-0000-4000-8000-000000000002"
	recoveryIssueOne     = "97100000-0000-4000-8000-000000000011"
	recoveryIssueTwo     = "97100000-0000-4000-8000-000000000012"
	recoveryLateIssue    = "97100000-0000-4000-8000-000000000013"
	recoveryPublicNote   = "97100000-0000-4000-8000-000000000021"
	recoveryPrivateNote  = "97100000-0000-4000-8000-000000000022"
	recoveryPlainNote    = "97100000-0000-4000-8000-000000000023"
	recoveryIssueFile    = "97100000-0000-4000-8000-000000000031"
	recoveryPublicFile   = "97100000-0000-4000-8000-000000000032"
	recoveryPrivateFile  = "97100000-0000-4000-8000-000000000033"
	recoveryExtraFile    = "97100000-0000-4000-8000-000000000034"
	recoveryReporter     = "recovery-reporter-1"
	recoveryObserver     = "recovery-reporter-2"
	recoveryPassword     = "epic-971-fixture-only"
	recoveryURLSecret    = "epic971-url-password"
	recoverySummaryOne   = "Recovery rehearsal summary one"
	recoverySummaryTwo   = "Recovery rehearsal summary two"
	recoveryDescription  = "Recovery rehearsal description text"
	recoveryPublicText   = "Recovery rehearsal public note text"
	recoveryPrivateText  = "Recovery rehearsal private note text"
	recoveryPlainText    = "Recovery rehearsal plain note text"
	recoveryIssueName    = "recovery-issue-proof.txt"
	recoveryPublicName   = "recovery-public-proof.txt"
	recoveryPrivateName  = "recovery-private-proof.txt"
	recoveryIssueBytes   = "recovery issue attachment bytes"
	recoveryPublicBytes  = "recovery public attachment bytes"
	recoveryPrivateBytes = "recovery private attachment bytes"
	recoveryTablesCheck  = "Every table of the application schema can be read"
)

type recoveryFixture struct {
	startupFixture
	pgDump, pgRestore string
	port              string
}

var recoveryDatabases atomic.Int64

// newRecoveryFixture provisions the migration and runtime roles in the
// disposable cluster, applies the packaged migrations as the migration role,
// applies the documented runtime grants and seeds synthetic data.
func newRecoveryFixture(t *testing.T) recoveryFixture {
	t.Helper()
	f := recoveryFixture{startupFixture: provisionStartupFixture(t)}
	f.pgDump = envOr("MANTIS_PILOT_PG_DUMP", "pg_dump")
	f.pgRestore = envOr("MANTIS_PILOT_PG_RESTORE", "pg_restore")
	requireServerMajor(t, f.pgDump)
	requireServerMajor(t, f.pgRestore)
	parsed, err := url.Parse(f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	f.port = parsed.Port()
	if err := operations.RunMigration(t.Context(), io.Discard, "apply", f.connection(t, f.owner, f.schema), f.schema); err != nil {
		t.Fatalf("setup: apply migrations: %v", err)
	}
	f.grantRuntime(t)
	f.seed(t)
	return f
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// requireServerMajor refuses a client tool whose major version differs from the
// PostgreSQL 16 server; the mismatch is a setup error, not a criterion failure.
func requireServerMajor(t *testing.T, program string) {
	t.Helper()
	output, err := exec.CommandContext(t.Context(), program, "--version").Output()
	if err != nil || !regexp.MustCompile(`\(PostgreSQL\) 16\.`).Match(output) {
		t.Fatalf("setup error: %s must be the PostgreSQL 16 client (set MANTIS_PILOT_PG_DUMP and MANTIS_PILOT_PG_RESTORE): %q %v", program, output, err)
	}
}

// databaseURL is the connection of a role to one database of the cluster.
func (f recoveryFixture) databaseURL(t *testing.T, role, path, database string) string {
	t.Helper()
	parsed, err := url.Parse(f.connection(t, role, path))
	if err != nil {
		t.Fatal(err)
	}
	if database != "" {
		parsed.Path = "/" + database
	}
	return parsed.String()
}

func (f recoveryFixture) connect(t *testing.T, role, database string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.databaseURL(t, role, f.schema, database))
	if err != nil {
		t.Fatalf("setup: connect %s: %v", database, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func mustExec(t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("setup: %v: %s", err, sql)
	}
}

// seed writes the synthetic issues, notes and attachments as the migration role.
func (f recoveryFixture) seed(t *testing.T) {
	t.Helper()
	conn := f.connect(t, f.owner, "")
	mustExec(t, conn, `INSERT INTO projects (id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility)
		VALUES ($1,'Recovery rehearsal',true,true,'new','open','public')`, recoveryProject)
	mustExec(t, conn, `INSERT INTO project_categories (id,project_id,name,enabled,default_handler_id) VALUES ($1,$2,'Recovery',true,NULL)`,
		recoveryCategory, recoveryProject)
	mustExec(t, conn, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25),($1,$3,25)`,
		recoveryProject, recoveryReporter, recoveryObserver)
	// 'Zed' and 'adam' sort in opposite orders in the C collation and in ICU.
	mustExec(t, conn, `INSERT INTO project_actor_roles (actor_id, role_level) VALUES ('Zed',25),('adam',40)`)
	for _, issue := range [][2]string{{recoveryIssueOne, recoverySummaryOne}, {recoveryIssueTwo, recoverySummaryTwo}} {
		mustExec(t, conn, `INSERT INTO issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,
			status,resolution,visibility,created_at,updated_at) VALUES ($1,$2,$3,$4,$5,$6,'Recovery steps','Recovery information',
			'new','open','public','2025-03-04 05:06:07.123456+00','2025-03-05 06:07:08.5+00')`,
			issue[0], recoveryProject, recoveryCategory, recoveryReporter, issue[1], recoveryDescription)
		mustExec(t, conn, `INSERT INTO issue_history (issue_id,actor_id,event_type,created_at) VALUES ($1,$2,'issue_created','2025-03-04 05:06:07.123456+00')`,
			issue[0], recoveryReporter)
	}
	mustExec(t, conn, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility,created_at) VALUES
		($1,$4,$5,$6,'public','2025-03-06 01:02:03+00'),
		($2,$4,$5,$7,'private','2025-03-06 01:02:04+00'),
		($3,$4,$5,$8,'public','2025-03-06 01:02:05+00')`,
		recoveryPublicNote, recoveryPrivateNote, recoveryPlainNote, recoveryIssueOne, recoveryReporter,
		recoveryPublicText, recoveryPrivateText, recoveryPlainText)
	for _, file := range []struct{ id, note, name, content string }{
		{recoveryIssueFile, "", recoveryIssueName, recoveryIssueBytes},
		{recoveryPublicFile, recoveryPublicNote, recoveryPublicName, recoveryPublicBytes},
		{recoveryPrivateFile, recoveryPrivateNote, recoveryPrivateName, recoveryPrivateBytes},
	} {
		mustExec(t, conn, `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
			VALUES ($1,$2,NULLIF($3,'')::uuid,$4,$5,'text/plain',$6,$7)`,
			file.id, recoveryIssueOne, file.note, recoveryReporter, file.name, len(file.content), []byte(file.content))
	}
}

// env is the operator environment of the recovery commands against one database.
func (f recoveryFixture) env(t *testing.T, database string, overrides map[string]string) func(string) string {
	t.Helper()
	values := map[string]string{
		"MANTIS_MIGRATION_DATABASE_URL": f.databaseURL(t, f.owner, f.schema, database),
		"MANTIS_APPLICATION_SCHEMA":     f.schema,
		"MANTIS_PG_DUMP":                f.pgDump,
	}
	for key, value := range overrides {
		values[key] = value
	}
	return func(name string) string { return values[name] }
}

func runRecoveryCommand(getenv func(string) string, args ...string) (int, string) {
	var out bytes.Buffer
	code := runRecovery(append([]string{"recovery"}, args...), getenv, &out)
	return code, out.String()
}

// writeManifest runs `mantis recovery manifest` into a new directory.
func (f recoveryFixture) writeManifest(t *testing.T, getenv func(string) string) (manifest, backup string, raw []byte) {
	t.Helper()
	dir := t.TempDir()
	manifest, backup = filepath.Join(dir, "recovery.json"), filepath.Join(dir, "recovery.dump")
	code, output := runRecoveryCommand(getenv, "manifest", "--out", manifest, "--backup", backup)
	if code != 0 {
		t.Fatalf("manifest exit %d, want 0: %s", code, output)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatalf("manifest file: %v", err)
	}
	return manifest, backup, raw
}

func decodeManifest(t *testing.T, raw []byte) operations.RecoveryManifest {
	t.Helper()
	var manifest operations.RecoveryManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("manifest is not JSON: %v", err)
	}
	return manifest
}

// createDatabase creates an empty database where the migration role may create
// schemas; it is dropped before the harness drops the roles.
func (f recoveryFixture) createDatabase(t *testing.T, options string) string {
	t.Helper()
	name := fmt.Sprintf("%s_r%d", f.schema, recoveryDatabases.Add(1))
	f.exec(t, "CREATE DATABASE "+name+" "+options)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := f.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop restore database: %v", err)
		}
	})
	f.exec(t, "GRANT CREATE ON DATABASE "+name+" TO "+f.owner)
	return name
}

// restore restores a backup as the migration role with owners and grants as
// dumped, into a new empty database, and returns the database and duration.
func (f recoveryFixture) restore(t *testing.T, backup, options string) (string, time.Duration) {
	t.Helper()
	database := f.createDatabase(t, options)
	command := exec.CommandContext(t.Context(), f.pgRestore, "--single-transaction", "--exit-on-error", "--no-password", "--dbname="+database, backup)
	command.Env = append(os.Environ(), "PGHOST=127.0.0.1", "PGPORT="+f.port, "PGUSER="+f.owner, "PGDATABASE="+database, "PGSSLMODE=disable")
	started := time.Now()
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("setup: pg_restore as the migration role: %v: %s", err, output)
	}
	return database, time.Since(started)
}

var (
	tableLine      = regexp.MustCompile(`(?m)^TABLE\t([a-z_0-9]+)\t([^\t\n]+)(.*)$`)
	attachmentLine = regexp.MustCompile(`(?m)^ATTACHMENT\t([0-9a-f-]+)\t(.*)$`)
)

// tableStatuses maps each table line of verify to its status and remainder.
func tableStatuses(output string) map[string]string {
	lines := map[string]string{}
	for _, match := range tableLine.FindAllStringSubmatch(output, -1) {
		lines[match[1]] = match[2] + match[3]
	}
	return lines
}

func manifestTableNames(manifest operations.RecoveryManifest) []string {
	names := make([]string, len(manifest.Tables))
	for i, table := range manifest.Tables {
		names[i] = table.Name
	}
	return names
}

// assertAllMatched checks one matched line for each table of the manifest and
// one for the attachments with their number.
func assertAllMatched(t *testing.T, output string, manifest operations.RecoveryManifest) {
	t.Helper()
	statuses := tableStatuses(output)
	if len(manifest.Tables) == 0 || len(statuses) != len(manifest.Tables) {
		t.Fatalf("verify printed %d table lines for %d manifest tables: %s", len(statuses), len(manifest.Tables), output)
	}
	for _, table := range manifest.Tables {
		if want := fmt.Sprintf("matched\t%d", table.Count); statuses[table.Name] != want {
			t.Fatalf("table %s = %q, want %q", table.Name, statuses[table.Name], want)
		}
	}
	if want := fmt.Sprintf("ATTACHMENTS\tmatched\t%d\n", len(manifest.Attachments)); !strings.Contains(output, want) || len(manifest.Attachments) == 0 {
		t.Fatalf("verify did not report %d matched attachments: %s", len(manifest.Attachments), output)
	}
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// privilegeSnapshot lists the owners and access lists of the schema and its
// relations and columns; role names are shared by the databases of the cluster.
func privilegeSnapshot(t *testing.T, conn *pgx.Conn, schema string) string {
	t.Helper()
	var snapshot string
	err := conn.QueryRow(t.Context(), `SELECT COALESCE(string_agg(line, E'\n' ORDER BY line COLLATE "C"), '') FROM (
		SELECT 'schema ' || n.nspname || ' owner ' || pg_catalog.pg_get_userbyid(n.nspowner) || ' acl ' || COALESCE(n.nspacl::text, '') AS line
			FROM pg_catalog.pg_namespace n WHERE n.nspname = $1
		UNION ALL
		SELECT 'relation ' || c.relname || ' ' || c.relkind::text || ' owner ' || pg_catalog.pg_get_userbyid(c.relowner) || ' acl ' || COALESCE(c.relacl::text, '')
			FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relkind IN ('r', 'p', 'S', 'v')
		UNION ALL
		SELECT 'column ' || c.relname || '.' || a.attname || ' acl ' || a.attacl::text
			FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND a.attnum > 0 AND NOT a.attisdropped AND a.attacl IS NOT NULL
	) lines`, schema).Scan(&snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// contentSnapshot is every row of the application schema, for "writes nothing".
func contentSnapshot(t *testing.T, conn *pgx.Conn, schema string) string {
	t.Helper()
	rows, err := conn.Query(t.Context(), `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind = 'r' ORDER BY c.relname COLLATE "C"`, schema)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var snapshot strings.Builder
	for _, table := range tables {
		var content string
		if err := conn.QueryRow(t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t)::text COLLATE "C")::text, '') FROM `+
			pgx.Identifier{schema, table}.Sanitize()+` t`).Scan(&content); err != nil {
			t.Fatal(err)
		}
		snapshot.WriteString(table + "=" + content + "\n")
	}
	return snapshot.String()
}

type recoveryServer struct {
	base      string
	authority string
	client    *http.Client
}

// serveArtifact starts the artifact against a database and keeps it listening
// until the test ends.
func serveArtifact(t *testing.T, a startupArtifact, accounts, dsn, schema string) recoveryServer {
	t.Helper()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	if err := reserved.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, a.binary, "-listen", address, "-authority", address, "-accounts", accounts, "-tls-cert", a.cert, "-tls-key", a.key)
	command.Env = append(os.Environ(), "MANTIS_PILOT_DATABASE_URL="+dsn, "MANTIS_APPLICATION_SCHEMA="+schema)
	var log bytes.Buffer
	command.Stdout, command.Stderr = &log, &log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	certificate, err := os.ReadFile(a.cert)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certificate) {
		t.Fatal("load fixture certificate")
	}
	client := &http.Client{Timeout: 5 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	server := recoveryServer{base: "https://" + address, authority: address, client: client}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			done <- err
			t.Fatalf("the artifact did not start against the restored database: %v: %s", err, log.String())
		default:
		}
		if status, _ := server.get(t, "/workspace/sign-in", ""); status == http.StatusOK {
			return server
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the artifact did not listen before the deadline: %s", log.String())
	return server
}

func (s recoveryServer) get(t *testing.T, path, session string) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, s.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session != "" {
		request.AddCookie(&http.Cookie{Name: "__Host-mantis_session", Value: session})
	}
	response, err := s.client.Do(request)
	if err != nil {
		return 0, nil
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, body
}

func (s recoveryServer) signIn(t *testing.T, username string) string {
	t.Helper()
	form := url.Values{"username": {username}, "password": {recoveryPassword}}
	request, err := http.NewRequest(http.MethodPost, s.base+"/workspace/sign-in", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://"+s.authority)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	for _, cookie := range response.Cookies() {
		if cookie.Name == "__Host-mantis_session" && cookie.Value != "" {
			return cookie.Value
		}
	}
	t.Fatalf("sign-in as %s = %d without a session", username, response.StatusCode)
	return ""
}

// recoveryAccounts writes the two synthetic Reporter accounts.
func recoveryAccounts(t *testing.T) string {
	t.Helper()
	verifier, err := bcrypt.GenerateFromPassword([]byte(recoveryPassword), 12)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []map[string]any{
		{"id": recoveryReporter, "username": "recovery-reporter", "bcrypt": string(verifier), "enabled": true},
		{"id": recoveryObserver, "username": "recovery-observer", "bcrypt": string(verifier), "enabled": true},
	}
	raw, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var queueIssueID = regexp.MustCompile(`data-issue-id="([^"]+)"`)

// TestCase 19793b29-db9a-4ebf-977d-f5c65882c4e1
func TestRecoveryRestoreRoundTripServesRestoredContent(t *testing.T) {
	f := newRecoveryFixture(t)
	artifact := buildStartupArtifact(t)
	accounts := recoveryAccounts(t)
	manifestPath, backup, raw := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, raw)
	restored, duration := f.restore(t, backup, "")
	// Measurement, not a gate (recovery objectives are Epic 979's).
	t.Logf("MEASUREMENT restore duration: %s", duration)

	// UR-317 c:6393bf67 verify exits 0 and reports every table and attachment as matched.
	code, output := runRecoveryCommand(f.env(t, restored, nil), "verify", "--manifest", manifestPath)
	if code != 0 {
		t.Fatalf("verify against the restore exit %d, want 0: %s", code, output)
	}
	assertAllMatched(t, output, manifest)

	// UR-317 c:6393bf67 ownership and the runtime role's grants are restored as dumped.
	source, target := f.connect(t, "postgres", ""), f.connect(t, "postgres", restored)
	var owner string
	if err := target.QueryRow(t.Context(), `SELECT pg_catalog.pg_get_userbyid(nspowner) FROM pg_catalog.pg_namespace WHERE nspname = $1`, f.schema).Scan(&owner); err != nil || owner != f.owner {
		t.Fatalf("restored schema owner = %q (%v), want the migration role", owner, err)
	}
	sourcePrivileges, targetPrivileges := privilegeSnapshot(t, source, f.schema), privilegeSnapshot(t, target, f.schema)
	if !strings.Contains(sourcePrivileges, f.login+"=") || sourcePrivileges != targetPrivileges {
		t.Fatalf("restored privileges differ from the source:\nsource:\n%s\nrestored:\n%s", sourcePrivileges, targetPrivileges)
	}

	// UR-317 c:6393bf67 the application starts and serves the restored content.
	server := serveArtifact(t, artifact, accounts, f.databaseURL(t, f.login, f.schema, restored), f.schema)
	if status, body := server.get(t, "/readyz", ""); status != http.StatusOK || strings.TrimSpace(string(body)) != "ready" {
		t.Fatalf("/readyz = %d %q, want 200 ready", status, body)
	}
	reporter, observer := server.signIn(t, "recovery-reporter"), server.signIn(t, "recovery-observer")
	status, body := server.get(t, "/workspace?project="+recoveryProject, reporter)
	var listed []string
	for _, match := range queueIssueID.FindAllStringSubmatch(string(body), -1) {
		listed = append(listed, match[1])
	}
	slices.Sort(listed)
	if status != http.StatusOK || !slices.Equal(listed, []string{recoveryIssueOne, recoveryIssueTwo}) {
		t.Fatalf("queue of the restored issues = %d %v", status, listed)
	}
	wantSHA := map[string]string{}
	for _, attachment := range manifest.Attachments {
		wantSHA[attachment.ID] = attachment.SHA256
	}
	content := func(file string) string {
		return "/workspace/api/issues/" + recoveryIssueOne + "/attachments/" + file + "/content"
	}
	for _, file := range []string{recoveryIssueFile, recoveryPublicFile, recoveryPrivateFile} {
		status, body := server.get(t, content(file), reporter)
		sum := sha256.Sum256(body)
		if status != http.StatusOK || wantSHA[file] == "" || hex.EncodeToString(sum[:]) != wantSHA[file] {
			t.Fatalf("authorized download of %s = %d sha %x, manifest %q", file, status, sum, wantSHA[file])
		}
	}
	if status, body := server.get(t, content(recoveryPrivateFile), observer); status != http.StatusNotFound || !strings.Contains(string(body), "attachment_unavailable") {
		t.Fatalf("second Reporter's private-note attachment read = %d %s, want 404", status, body)
	}
}

// TestCase 55a2bfd7-7f42-41c5-ae3a-8d0263102900
func TestRecoveryVerifyDetectsDamagedRestore(t *testing.T) {
	f := newRecoveryFixture(t)
	manifestPath, backup, raw := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, raw)
	restored, _ := f.restore(t, backup, "")
	damage := f.connect(t, "postgres", restored)
	mustExec(t, damage, `DELETE FROM issue_notes WHERE id = $1`, recoveryPlainNote)
	mustExec(t, damage, `UPDATE issue_attachments SET bytes = set_byte(bytes, 0, get_byte(bytes, 0) # 1) WHERE id = $1`, recoveryPublicFile)

	code, output := runRecoveryCommand(f.env(t, restored, nil), "verify", "--manifest", manifestPath)
	// UR-317 c:729e8959 verify exits 1 and names the damage.
	if code != 1 {
		t.Fatalf("verify of a damaged restore exit %d, want 1: %s", code, output)
	}
	statuses := tableStatuses(output)
	if got := statuses["issue_notes"]; got != "differs\tmanifest 3\tdatabase 2\tdigest differs" {
		t.Fatalf("issue_notes line = %q: %s", got, output)
	}
	if !regexp.MustCompile(`(?m)^ATTACHMENT\t` + recoveryPublicFile + `\tdiffers\tsha256$`).MatchString(output) {
		t.Fatalf("the changed attachment is not named by its ID as differing in SHA-256: %s", output)
	}
	if len(attachmentLine.FindAllString(output, -1)) != 1 {
		t.Fatalf("verify named more than the changed attachment: %s", output)
	}
	// The changed byte also changes the issue_attachments content digest (SR-382 c:458526cb);
	// every other table matches.
	if got := statuses["issue_attachments"]; got != "differs\tmanifest 3\tdatabase 3\tdigest differs" {
		t.Fatalf("issue_attachments line = %q", got)
	}
	for _, table := range manifest.Tables {
		if table.Name == "issue_notes" || table.Name == "issue_attachments" {
			continue
		}
		if want := fmt.Sprintf("matched\t%d", table.Count); statuses[table.Name] != want {
			t.Fatalf("table %s = %q, want %q", table.Name, statuses[table.Name], want)
		}
	}
	for _, content := range []string{recoveryPlainText, recoveryPublicText, recoveryPrivateText, recoveryPublicBytes, recoveryPublicName} {
		if strings.Contains(output, content) {
			t.Fatalf("verify printed content %q", content)
		}
	}
}

// TestCase d2e10247-6a85-40a4-8b0a-985b5288ac79
func TestRecoveryRollbackByRestoringPreUpgradeBackup(t *testing.T) {
	f := newRecoveryFixture(t)
	artifact := buildStartupArtifact(t)
	accounts := recoveryAccounts(t)
	manifestPath, backup, raw := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, raw)
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	next := len(packaged.Steps) + 1
	// A newer artifact's upgrade: one ledger version beyond the packaged sequence.
	owner := f.connect(t, f.owner, "")
	mustExec(t, owner, `CREATE TABLE rehearsal_upgrade (id integer PRIMARY KEY)`)
	mustExec(t, owner, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, repeat('a', 64))`,
		next, fmt.Sprintf("%04d_rehearsal_upgrade.sql", next))

	// UR-317 c:e3a82bfa the current artifact refuses the upgraded schema and never listens.
	artifact.checkListener(t, f.connection(t, f.login, f.schema), f.schema,
		fmt.Sprintf("ledger version %d is outside the packaged migration sequence", next))
	code, output := runRecoveryCommand(f.env(t, "", nil), "verify", "--manifest", manifestPath)
	if code != 1 || !strings.Contains(output, "\tledger mismatch") || tableLine.MatchString(output) {
		t.Fatalf("verify against the upgraded schema exit %d, want 1 with ledger mismatch: %s", code, output)
	}

	// UR-317 c:e3a82bfa the pre-upgrade backup restores, verifies and serves.
	restored, _ := f.restore(t, backup, "")
	code, output = runRecoveryCommand(f.env(t, restored, nil), "verify", "--manifest", manifestPath)
	if code != 0 {
		t.Fatalf("verify against the restored pre-upgrade backup exit %d, want 0: %s", code, output)
	}
	assertAllMatched(t, output, manifest)
	server := serveArtifact(t, artifact, accounts, f.databaseURL(t, f.login, f.schema, restored), f.schema)
	if status, body := server.get(t, "/readyz", ""); status != http.StatusOK || strings.TrimSpace(string(body)) != "ready" {
		t.Fatalf("/readyz after rollback = %d %q, want 200 ready", status, body)
	}
}

// TestCase dadc7744-f065-4879-9446-fae9d6de0e20
func TestRecoveryManifestIsDeterministicSnapshot(t *testing.T) {
	f := newRecoveryFixture(t)
	_, backup, first := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, first)

	// SR-382 c:04c4d0cc the manifest's content: format, ledger, tables in name order, attachments in ID order.
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	if manifest.FormatVersion != 1 || len(manifest.Ledger) != len(packaged.Steps) {
		t.Fatalf("manifest format %d with %d ledger entries, want 1 and %d", manifest.FormatVersion, len(manifest.Ledger), len(packaged.Steps))
	}
	for i, step := range packaged.Steps {
		if entry := manifest.Ledger[i]; entry.Version != step.Version || entry.Name != step.Name || entry.Checksum != step.Checksum {
			t.Fatalf("ledger entry %d = %+v, want %+v", i, entry, step)
		}
	}
	var tables []string
	rows, err := f.admin.Query(t.Context(), `SELECT c.relname FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1 AND c.relkind = 'r' ORDER BY c.relname COLLATE "C"`, f.schema)
	if err == nil {
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatal(err)
	}
	if names := manifestTableNames(manifest); !slices.Equal(names, tables) {
		t.Fatalf("manifest tables %v, want every table of the schema in name order %v", names, tables)
	}
	for _, table := range manifest.Tables {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(table.Digest) {
			t.Fatalf("table %s digest %q", table.Name, table.Digest)
		}
	}
	note := func(id string) *string { return &id }
	want := []operations.RecoveryAttachment{
		{ID: recoveryIssueFile, IssueID: recoveryIssueOne, ByteCount: int64(len(recoveryIssueBytes)), SHA256: sha256Hex(recoveryIssueBytes)},
		{ID: recoveryPublicFile, IssueID: recoveryIssueOne, NoteID: note(recoveryPublicNote), ByteCount: int64(len(recoveryPublicBytes)), SHA256: sha256Hex(recoveryPublicBytes)},
		{ID: recoveryPrivateFile, IssueID: recoveryIssueOne, NoteID: note(recoveryPrivateNote), ByteCount: int64(len(recoveryPrivateBytes)), SHA256: sha256Hex(recoveryPrivateBytes)},
	}
	if got, _ := json.Marshal(manifest.Attachments); string(got) != string(must(json.Marshal(want))) {
		t.Fatalf("manifest attachments %s, want %s", got, must(json.Marshal(want)))
	}

	// SR-382 c:04c4d0cc two runs against an unchanged schema are byte-identical.
	if _, _, second := f.writeManifest(t, f.env(t, "", nil)); !bytes.Equal(first, second) {
		t.Fatalf("second manifest differs:\n%s\n%s", first, second)
	}

	// SR-382 c:04c4d0cc changed session defaults of the connecting role do not change the manifest.
	f.exec(t, "ALTER ROLE "+f.owner+" SET TimeZone = 'America/New_York'; ALTER ROLE "+f.owner+" SET DateStyle = 'SQL, DMY'; "+
		"ALTER ROLE "+f.owner+" SET IntervalStyle = 'sql_standard'; ALTER ROLE "+f.owner+" SET extra_float_digits = 0; "+
		"ALTER ROLE "+f.owner+" SET bytea_output = 'escape'")
	changed := f.connect(t, f.owner, "")
	var created, bytesText string
	if err := changed.QueryRow(t.Context(), `SELECT created_at::text, (SELECT bytes::text FROM issue_attachments ORDER BY id LIMIT 1) FROM issues ORDER BY id LIMIT 1`).Scan(&created, &bytesText); err != nil {
		t.Fatal(err)
	}
	if created == "2025-03-04 05:06:07.123456+00" || strings.HasPrefix(bytesText, `\x`) {
		t.Fatalf("setup: the role defaults did not change the text forms: %q %q", created, bytesText)
	}
	if _, _, third := f.writeManifest(t, f.env(t, "", nil)); !bytes.Equal(first, third) {
		t.Fatalf("manifest under changed session defaults differs:\n%s\n%s", first, third)
	}
	f.exec(t, "ALTER ROLE "+f.owner+" RESET ALL")

	// SR-382 c:04c4d0cc a copy in a C database and in a non-C ICU database write the same manifest;
	// the test proves the two collations order 'Zed' and 'adam' differently here.
	cDatabase, _ := f.restore(t, backup, "TEMPLATE template0 ENCODING 'UTF8' LOCALE_PROVIDER libc LOCALE 'C'")
	icuDatabase, _ := f.restore(t, backup, "TEMPLATE template0 ENCODING 'UTF8' LOCALE_PROVIDER icu ICU_LOCALE 'en-US' LOCALE 'C'")
	order := func(database string) string {
		var first string
		conn := f.connect(t, "postgres", database)
		if err := conn.QueryRow(t.Context(), `SELECT actor_id FROM project_actor_roles ORDER BY actor_id LIMIT 1`).Scan(&first); err != nil {
			t.Fatal(err)
		}
		return first
	}
	if order(cDatabase) != "Zed" || order(icuDatabase) != "adam" {
		t.Fatalf("setup: C and ICU collations do not order the actor ids differently: %q %q", order(cDatabase), order(icuDatabase))
	}
	for _, database := range []string{cDatabase, icuDatabase} {
		if _, _, copied := f.writeManifest(t, f.env(t, database, nil)); !bytes.Equal(first, copied) {
			t.Fatalf("manifest of the copy in %s differs:\n%s\n%s", database, first, copied)
		}
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func digestsByTable(manifest operations.RecoveryManifest) map[string]string {
	digests := map[string]string{}
	for _, table := range manifest.Tables {
		digests[table.Name] = fmt.Sprintf("%d %s", table.Count, table.Digest)
	}
	return digests
}

func changedTables(before, after operations.RecoveryManifest) []string {
	var changed []string
	a, b := digestsByTable(before), digestsByTable(after)
	for name, value := range a {
		if b[name] != value {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

// TestCase 2ec4c91a-552f-4890-bb28-cf8f5676a673
func TestRecoveryManifestDigestsChangeOnlyForChangedStore(t *testing.T) {
	f := newRecoveryFixture(t)
	_, _, raw := f.writeManifest(t, f.env(t, "", nil))
	before := decodeManifest(t, raw)
	owner := f.connect(t, f.owner, "")

	// SR-382 c:458526cb one changed row changes that table's digest and no other.
	mustExec(t, owner, `UPDATE issues SET summary = summary || '.' WHERE id = $1`, recoveryIssueTwo)
	_, _, raw = f.writeManifest(t, f.env(t, "", nil))
	afterRow := decodeManifest(t, raw)
	if changed := changedTables(before, afterRow); !slices.Equal(changed, []string{"issues"}) || len(before.Tables) == 0 {
		t.Fatalf("tables changed by one issue row = %v, want [issues]", changed)
	}
	if got, want := must(json.Marshal(afterRow.Attachments)), must(json.Marshal(before.Attachments)); !bytes.Equal(got, want) || len(before.Attachments) == 0 {
		t.Fatalf("attachments changed by an issue row: %s", got)
	}

	// SR-382 c:458526cb one changed attachment byte changes that SHA-256 and the issue_attachments digest only.
	mustExec(t, owner, `UPDATE issue_attachments SET bytes = set_byte(bytes, 3, get_byte(bytes, 3) # 1) WHERE id = $1`, recoveryPrivateFile)
	_, _, raw = f.writeManifest(t, f.env(t, "", nil))
	afterByte := decodeManifest(t, raw)
	if changed := changedTables(afterRow, afterByte); !slices.Equal(changed, []string{"issue_attachments"}) {
		t.Fatalf("tables changed by one attachment byte = %v, want [issue_attachments]", changed)
	}
	for i, attachment := range afterByte.Attachments {
		previous := afterRow.Attachments[i]
		changed := attachment.SHA256 != previous.SHA256
		if attachment.ID != previous.ID || attachment.ByteCount != previous.ByteCount || changed != (attachment.ID == recoveryPrivateFile) {
			t.Fatalf("attachment %s: %+v, before %+v", attachment.ID, attachment, previous)
		}
	}
}

// TestCase a03bf4aa-f84e-4fd7-8e28-1704912600cc
func TestRecoveryManifestHoldsNoCredentialsOrContent(t *testing.T) {
	f := newRecoveryFixture(t)
	withPassword, err := url.Parse(f.databaseURL(t, f.owner, f.schema, ""))
	if err != nil {
		t.Fatal(err)
	}
	withPassword.User = url.UserPassword(f.owner, recoveryURLSecret)
	getenv := f.env(t, "", map[string]string{"MANTIS_MIGRATION_DATABASE_URL": withPassword.String()})
	manifestPath, _, raw := f.writeManifest(t, getenv)
	manifest := decodeManifest(t, raw)
	if len(manifest.Tables) == 0 || len(manifest.Attachments) != 3 {
		t.Fatalf("the manifest lists %d tables and %d attachments", len(manifest.Tables), len(manifest.Attachments))
	}
	// SR-382 c:fd2e4476 no connection setting and no content.
	text := string(raw)
	forbidden := []string{withPassword.String(), "postgres://", "postgresql://", f.owner, recoveryURLSecret, "127.0.0.1", "localhost",
		recoverySummaryOne, recoverySummaryTwo, recoveryDescription, "Recovery steps", "Recovery information",
		recoveryPublicText, recoveryPrivateText, recoveryPlainText, recoveryIssueName, recoveryPublicName, recoveryPrivateName}
	for _, content := range []string{recoveryIssueBytes, recoveryPublicBytes, recoveryPrivateBytes} {
		forbidden = append(forbidden, content, hex.EncodeToString([]byte(content)), base64.StdEncoding.EncodeToString([]byte(content)))
	}
	for _, value := range forbidden {
		if strings.Contains(text, value) {
			t.Fatalf("manifest %s holds %q", manifestPath, value)
		}
	}
	// The port: no number and no non-digest string carries it.
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	var walk func(any)
	walk = func(value any) {
		switch v := value.(type) {
		case map[string]any:
			for key, inner := range v {
				if strings.Contains(key, f.port) {
					t.Fatalf("manifest key %q holds the port", key)
				}
				walk(inner)
			}
		case []any:
			for _, inner := range v {
				walk(inner)
			}
		case float64:
			if fmt.Sprint(v) == f.port {
				t.Fatal("manifest holds the port as a number")
			}
		case string:
			if !digest.MatchString(v) && strings.Contains(v, f.port) {
				t.Fatalf("manifest value %q holds the port", v)
			}
		}
	}
	walk(generic)
}

// TestCase c66e05e3-bf86-4023-aed6-632c6aa1b67b
func TestRecoveryManifestRefusesUnreadySchema(t *testing.T) {
	f := newRecoveryFixture(t)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	unreachable := fmt.Sprintf("postgresql://%s@127.0.0.1:%d/postgres?sslmode=disable&search_path=%s", f.owner, closedPort, f.schema)
	missing := f.schema + "_missing"
	var saved string
	if err := f.admin.QueryRow(t.Context(), "SELECT checksum FROM "+f.schema+".schema_migrations WHERE version = 2").Scan(&saved); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, change, undo, category, check string
		overrides                           map[string]string
	}{
		{name: "unreachable", category: "unreachable", check: operations.CheckConnection,
			overrides: map[string]string{"MANTIS_MIGRATION_DATABASE_URL": unreachable}},
		{name: "schema_mismatch", category: "schema mismatch", check: operations.CheckSchemaPath,
			overrides: map[string]string{"MANTIS_MIGRATION_DATABASE_URL": f.databaseURL(t, f.owner, missing, ""), "MANTIS_APPLICATION_SCHEMA": missing}},
		{name: "ledger_mismatch", category: "ledger mismatch", check: operations.CheckLedger,
			change: "UPDATE " + f.schema + ".schema_migrations SET checksum = repeat('0', 64) WHERE version = 2",
			undo:   "UPDATE " + f.schema + ".schema_migrations SET checksum = '" + saved + "' WHERE version = 2"},
		{name: "unreadable_table", category: "grant missing", check: recoveryTablesCheck,
			change: "REVOKE SELECT ON " + f.schema + ".issue_tags FROM " + f.owner,
			undo:   "GRANT SELECT ON " + f.schema + ".issue_tags TO " + f.owner},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.change != "" {
				f.exec(t, test.change)
				t.Cleanup(func() {
					if _, err := f.admin.Exec(context.Background(), test.undo); err != nil {
						t.Errorf("undo: %v", err)
					}
				})
			}
			dir := t.TempDir()
			manifest, backup := filepath.Join(dir, "recovery.json"), filepath.Join(dir, "recovery.dump")
			code, output := runRecoveryCommand(f.env(t, "", test.overrides), "manifest", "--out", manifest, "--backup", backup)
			// SR-382 c:9502a2e9 exit 1 with the category and check name of the first failure, and no file.
			if code != 1 || !strings.Contains(output, "\t"+test.check+"\t"+test.category) {
				t.Fatalf("manifest exit %d, want 1 naming %q and %q: %s", code, test.check, test.category, output)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Fatalf("a refused manifest left files: %v", entries)
			}
			if strings.Contains(output, f.owner) || strings.Contains(output, "postgresql://") {
				t.Fatalf("the refusal exposed connection settings: %s", output)
			}
		})
	}
}

// TestCase 1efd4af7-a72d-4287-9e57-c539274163b8
func TestRecoveryVerifyMatchesUnchangedSchema(t *testing.T) {
	f := newRecoveryFixture(t)
	manifestPath, _, raw := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, raw)
	before := contentSnapshot(t, f.admin, f.schema)
	code, output := runRecoveryCommand(f.env(t, "", nil), "verify", "--manifest", manifestPath)
	// SR-383 c:3158e32b one matched line per table and one for the attachments, exit 0.
	if code != 0 {
		t.Fatalf("verify exit %d, want 0: %s", code, output)
	}
	assertAllMatched(t, output, manifest)
	// SR-383 c:3158e32b verify writes nothing.
	if after := contentSnapshot(t, f.admin, f.schema); after != before {
		t.Fatal("verify changed the application schema's rows")
	}
}

// TestCase 0e2812a7-2178-4103-916f-5a2b8705c947
func TestRecoveryVerifyReportsDifferencesWithoutContent(t *testing.T) {
	f := newRecoveryFixture(t)
	_, _, raw := f.writeManifest(t, f.env(t, "", nil))
	manifest := decodeManifest(t, raw)
	// A table only in the manifest.
	manifest.Tables = append(manifest.Tables, operations.RecoveryTable{Name: "zz_retired_store", Count: 4, Digest: strings.Repeat("0", 64)})
	edited := filepath.Join(t.TempDir(), "edited.json")
	if err := os.WriteFile(edited, must(json.Marshal(manifest)), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := f.connect(t, f.owner, "")
	// A changed table, a table only in the database, and attachments missing, extra and changed.
	mustExec(t, owner, `INSERT INTO issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility)
		VALUES ($1,$2,$3,$4,'Recovery late summary','d','s','a','new','open','public')`, recoveryLateIssue, recoveryProject, recoveryCategory, recoveryReporter)
	mustExec(t, owner, `CREATE TABLE rehearsal_extra (id integer PRIMARY KEY)`)
	mustExec(t, owner, `INSERT INTO rehearsal_extra VALUES (1), (2)`)
	mustExec(t, owner, `DELETE FROM issue_attachments WHERE id = $1`, recoveryIssueFile)
	mustExec(t, owner, `INSERT INTO issue_attachments (id,issue_id,uploader_id,filename,media_type,byte_count,bytes) VALUES ($1,$2,$3,'extra.txt','text/plain',5,'extra'::bytea)`,
		recoveryExtraFile, recoveryIssueTwo, recoveryReporter)
	mustExec(t, owner, `UPDATE issue_attachments SET bytes = bytes || 'z'::bytea, byte_count = byte_count + 1 WHERE id = $1`, recoveryPrivateFile)

	code, output := runRecoveryCommand(f.env(t, "", nil), "verify", "--manifest", edited)
	// SR-383 c:d1471f21 each difference by name or ID, without content, exit 1.
	if code != 1 {
		t.Fatalf("verify exit %d, want 1: %s", code, output)
	}
	statuses := tableStatuses(output)
	for table, want := range map[string]string{
		"issues":            "differs\tmanifest 2\tdatabase 3\tdigest differs",
		"zz_retired_store":  "missing from database\tmanifest 4\tdatabase -",
		"rehearsal_extra":   "not in manifest\tmanifest -\tdatabase 2",
		"issue_attachments": "differs\tmanifest 3\tdatabase 3\tdigest differs",
		"projects":          "matched\t1",
	} {
		if statuses[table] != want {
			t.Fatalf("table %s = %q, want %q: %s", table, statuses[table], want, output)
		}
	}
	for _, want := range []string{
		"ATTACHMENTS\tdiffers\tmanifest 3\tdatabase 3\n",
		"ATTACHMENT\t" + recoveryIssueFile + "\tmissing from database\n",
		"ATTACHMENT\t" + recoveryExtraFile + "\tnot in manifest\n",
		"ATTACHMENT\t" + recoveryPrivateFile + "\tdiffers\tbyte count, sha256\n",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("verify output lacks %q: %s", want, output)
		}
	}
	for _, content := range []string{"Recovery late summary", recoverySummaryOne, recoveryPrivateText, recoveryPrivateBytes, recoveryPrivateName, "extra.txt", "'extra'"} {
		if strings.Contains(output, content) {
			t.Fatalf("verify printed content %q", content)
		}
	}
}

// TestCase e6c7f7ee-2e93-4577-9a89-beab740ce99a
func TestRecoveryVerifyStopsOnLedgerDifference(t *testing.T) {
	f := newRecoveryFixture(t)
	_, _, raw := f.writeManifest(t, f.env(t, "", nil))
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	last := len(packaged.Steps)
	for _, test := range []struct {
		name   string
		change func(*operations.RecoveryManifest)
		want   string
	}{
		{"changed_checksum", func(m *operations.RecoveryManifest) { m.Ledger[2].Checksum = strings.Repeat("f", 64) },
			fmt.Sprintf("LEDGER\tdiffers\tmanifest version %d\tdatabase version %d\tfirst differing version 3\n", last, last)},
		{"changed_name", func(m *operations.RecoveryManifest) { m.Ledger[0].Name = "0001_renamed.sql" },
			fmt.Sprintf("LEDGER\tdiffers\tmanifest version %d\tdatabase version %d\tfirst differing version 1\n", last, last)},
		{"shorter_ledger", func(m *operations.RecoveryManifest) { m.Ledger = m.Ledger[:len(m.Ledger)-1] },
			fmt.Sprintf("LEDGER\tdiffers\tmanifest version %d\tdatabase version %d\tfirst differing version %d\n", last-1, last, last)},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifest := decodeManifest(t, raw)
			if len(manifest.Ledger) != last {
				t.Fatalf("manifest ledger has %d entries, want %d", len(manifest.Ledger), last)
			}
			test.change(&manifest)
			path := filepath.Join(t.TempDir(), "edited.json")
			if err := os.WriteFile(path, must(json.Marshal(manifest)), 0o600); err != nil {
				t.Fatal(err)
			}
			code, output := runRecoveryCommand(f.env(t, "", nil), "verify", "--manifest", path)
			// SR-383 c:bf37c4cf both ledger versions and the first differing version; no table compared.
			if code != 1 || !strings.Contains(output, test.want) || tableLine.MatchString(output) || strings.Contains(output, "ATTACHMENT") {
				t.Fatalf("verify exit %d, want 1 with %q and no table: %s", code, test.want, output)
			}
		})
	}
}

// TestCase 037b4c9c-a202-45ab-892e-ee0675185bb7
func TestRecoveryVerifyRefusesMalformedManifest(t *testing.T) {
	// A listener that counts connections proves the refusal never connects.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var accepted atomic.Int64
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			conn.Close()
		}
	}()
	values := map[string]string{
		"MANTIS_MIGRATION_DATABASE_URL": "postgresql://recovery@" + listener.Addr().String() + "/postgres?sslmode=disable&search_path=mantis_app",
		"MANTIS_APPLICATION_SCHEMA":     "mantis_app",
	}
	getenv := func(name string) string { return values[name] }
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	valid := `{"format_version":1,"ledger":[],"tables":[],"attachments":[]}`
	for _, test := range []struct{ name, path, reason string }{
		{"unreadable", filepath.Join(dir, "absent.json"), "cannot be read"},
		{"invalid_json", write("invalid.json", `{"format_version":1,`), "not valid JSON"},
		{"trailing_data", write("trailing.json", valid+` {}`), "not valid JSON"},
		{"unknown_field", write("unknown.json", `{"format_version":1,"ledger":[],"tables":[],"attachments":[],"database_url":"x"}`), "unknown field"},
		{"unknown_version", write("version.json", `{"format_version":2,"ledger":[],"tables":[],"attachments":[]}`), "unknown format version"},
		{"missing_version", write("noversion.json", `{"ledger":[],"tables":[],"attachments":[]}`), "unknown format version"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, output := runRecoveryCommand(getenv, "verify", "--manifest", test.path)
			// SR-383 c:a6abab81 refused with the file and the reason, without connecting, exit 2.
			if code != 2 || !strings.Contains(output, test.path) || !strings.Contains(output, test.reason) {
				t.Fatalf("verify exit %d, want 2 naming %s and %q: %s", code, test.path, test.reason, output)
			}
		})
	}
	for _, args := range [][]string{
		{}, {"verify"}, {"verify", "--manifest"}, {"verify", "--manifest", "a.json", "b.json"},
		{"verify", "--out", "a.json"}, {"manifest", "--out", "a.json"}, {"manifest", "--backup", "a.dump"},
		{"manifest", "--out", "a.json", "--backup", "a.dump", "extra"}, {"restore"},
	} {
		code, output := runRecoveryCommand(getenv, args...)
		// SR-383 c:a6abab81 missing or extra arguments print the usage and exit 2.
		if code != 2 || !strings.Contains(output, recoveryUsage) {
			t.Fatalf("recovery %v exit %d, want 2 with usage: %s", args, code, output)
		}
	}
	if n := accepted.Load(); n != 0 {
		t.Fatalf("a refused command connected %d times", n)
	}
}

// TestCase dca5b2cd-16de-41c7-ac29-1023503dd64c
func TestRecoveryManifestAndBackupShareOneSnapshot(t *testing.T) {
	f := newRecoveryFixture(t)
	tools := t.TempDir()
	argsFile, goFile := filepath.Join(tools, "args"), filepath.Join(tools, "go")
	wrapper := filepath.Join(tools, "pg_dump")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + argsFile + ".tmp' && mv '" + argsFile + ".tmp' '" + argsFile + "'\n" +
		"while [ ! -f '" + goFile + "' ]; do sleep 0.05; done\nexec '" + f.pgDump + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	var issuesBefore int64
	if err := f.admin.QueryRow(t.Context(), "SELECT count(*) FROM "+f.schema+".issues").Scan(&issuesBefore); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	manifestPath, backup := filepath.Join(dir, "recovery.json"), filepath.Join(dir, "recovery.dump")
	type result struct {
		code   int
		output string
	}
	finished := make(chan result, 1)
	getenv := f.env(t, "", map[string]string{"MANTIS_PG_DUMP": wrapper})
	go func() {
		code, output := runRecoveryCommand(getenv, "manifest", "--out", manifestPath, "--backup", backup)
		finished <- result{code, output}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(argsFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			os.WriteFile(goFile, nil, 0o600)
			t.Fatal("pg_dump was not started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Another session commits an issue row after the manifest's read began.
	f.exec(t, `INSERT INTO `+f.schema+`.issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility)
		VALUES ('`+recoveryLateIssue+`','`+recoveryProject+`','`+recoveryCategory+`','`+recoveryReporter+`','Late','d','s','a','new','open','public')`)
	if err := os.WriteFile(goFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := <-finished
	if run.code != 0 {
		t.Fatalf("manifest exit %d, want 0: %s", run.code, run.output)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := decodeManifest(t, raw)
	// SR-382 c:4d6e408d pg_dump --format=custom of the schema in the manifest's snapshot, no credential on its command line.
	arguments, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSpace(string(arguments)), "\n")
	for _, want := range []string{"--format=custom", "--schema=" + f.schema} {
		if !slices.Contains(argv, want) {
			t.Fatalf("pg_dump arguments %q lack %q", argv, want)
		}
	}
	if !slices.ContainsFunc(argv, func(arg string) bool { return regexp.MustCompile(`^--snapshot=\S+$`).MatchString(arg) }) {
		t.Fatalf("pg_dump arguments %q name no snapshot", argv)
	}
	for _, credential := range []string{f.owner, "127.0.0.1", f.port, "postgres://", "postgresql://", "--password", "--username", "--host", "--dbname"} {
		if strings.Contains(string(arguments), credential) {
			t.Fatalf("pg_dump command line holds %q: %q", credential, argv)
		}
	}
	// SR-382 c:4d6e408d the row committed meanwhile is in neither the manifest nor the backup.
	counts := map[string]int64{}
	for _, table := range manifest.Tables {
		counts[table.Name] = table.Count
	}
	if counts["issues"] != issuesBefore {
		t.Fatalf("manifest issues count %d, want %d without the concurrent row", counts["issues"], issuesBefore)
	}
	restored, _ := f.restore(t, backup, "")
	var late bool
	if err := f.connect(t, "postgres", restored).QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM issues WHERE id = $1)`, recoveryLateIssue).Scan(&late); err != nil || late {
		t.Fatalf("the backup holds the concurrently committed row: %t %v", late, err)
	}
	if code, output := runRecoveryCommand(f.env(t, restored, nil), "verify", "--manifest", manifestPath); code != 0 {
		t.Fatalf("verify against the restored backup exit %d, want 0: %s", code, output)
	}

	// SR-382 c:4d6e408d a pg_dump that cannot run or fails: exit 1 naming the backup step, no file.
	failing := filepath.Join(tools, "failing")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho failed >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{filepath.Join(tools, "absent"), failing} {
		dir := t.TempDir()
		code, output := runRecoveryCommand(f.env(t, "", map[string]string{"MANTIS_PG_DUMP": program}),
			"manifest", "--out", filepath.Join(dir, "recovery.json"), "--backup", filepath.Join(dir, "recovery.dump"))
		if code != 1 || !strings.Contains(output, "\tBackup\t") {
			t.Fatalf("manifest with %s exit %d, want 1 naming the backup step: %s", program, code, output)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("a failed backup left files: %v", entries)
		}
	}
}

// TestCase 8fea0d2e-48bf-4fa2-941f-c6f854fb95e7
func TestRecoveryVerifyRefusesUnreadyDatabase(t *testing.T) {
	f := newRecoveryFixture(t)
	manifestPath, _, _ := f.writeManifest(t, f.env(t, "", nil))
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	missing := f.schema + "_missing"
	ledger := f.schema + ".schema_migrations"
	var checksum string
	if err := f.admin.QueryRow(t.Context(), "SELECT checksum FROM "+ledger+" WHERE version = 1").Scan(&checksum); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, change, undo, category string
		overrides                    map[string]string
	}{
		{name: "unreachable", category: "unreachable", overrides: map[string]string{"MANTIS_MIGRATION_DATABASE_URL": fmt.Sprintf(
			"postgresql://%s@127.0.0.1:%d/postgres?sslmode=disable&search_path=%s", f.owner, closedPort, f.schema)}},
		{name: "schema_mismatch", category: "schema mismatch", overrides: map[string]string{
			"MANTIS_MIGRATION_DATABASE_URL": f.databaseURL(t, f.owner, missing, ""), "MANTIS_APPLICATION_SCHEMA": missing}},
		{name: "changed_checksum", category: "ledger mismatch",
			change: "UPDATE " + ledger + " SET checksum = repeat('0', 64) WHERE version = 1",
			undo:   "UPDATE " + ledger + " SET checksum = '" + checksum + "' WHERE version = 1"},
		{name: "version_outside_sequence", category: "ledger mismatch",
			change: fmt.Sprintf("INSERT INTO %s (version, name, checksum) VALUES (%d, '%04d_later.sql', repeat('a', 64))", ledger, len(packaged.Steps)+1, len(packaged.Steps)+1),
			undo:   fmt.Sprintf("DELETE FROM %s WHERE version = %d", ledger, len(packaged.Steps)+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.change != "" {
				f.exec(t, test.change)
				t.Cleanup(func() {
					if _, err := f.admin.Exec(context.Background(), test.undo); err != nil {
						t.Errorf("undo: %v", err)
					}
				})
			}
			code, output := runRecoveryCommand(f.env(t, "", test.overrides), "verify", "--manifest", manifestPath)
			// SR-383 c:62b5d287 the diagnostics category; nothing compared; exit 1.
			if code != 1 || !strings.Contains(output, "\t"+test.category) || tableLine.MatchString(output) || strings.Contains(output, "LEDGER") || strings.Contains(output, "ATTACHMENT") {
				t.Fatalf("verify exit %d, want 1 with %q and no comparison: %s", code, test.category, output)
			}
		})
	}
}
