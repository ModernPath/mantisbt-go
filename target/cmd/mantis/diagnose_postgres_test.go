package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/operations"
	"mantisbtmodern.local/pilot/internal/transport/web"
	"mantisbtmodern.local/pilot/migrations"
)

const (
	diagnosticsAuthority = "diagnostics.test:8443"
	diagnosticsPassword  = "epic-970-fixture-only"
	sessionCookieName    = "__Host-mantis_session"
	checkPath            = "/workspace/admin/check"
	statisticsPath       = "/workspace/admin/statistics"
	installationPagePath = "/workspace/admin"
)

var diagnosticsVerifier = sync.OnceValues(func() ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(diagnosticsPassword), 12)
})

func fixedVersion(version string) func(context.Context, pgx.Tx) (string, error) {
	return func(context.Context, pgx.Tx) (string, error) { return version, nil }
}

func fixedDate() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

func fixtureOptions(version string) diagnoseOptions {
	return diagnoseOptions{now: fixedDate, serverVersion: fixedVersion(version)}
}

type diagnosticsStack struct {
	fixture  startupFixture
	dsn      string
	handler  *web.Server
	sessions *identity.Service
	tokens   map[string]string
}

// newDiagnosticsStack provisions a migrated schema and composes the HTTPS
// handler as main does, with accounts read from an account file.
func newDiagnosticsStack(t *testing.T, options diagnoseOptions) diagnosticsStack {
	t.Helper()
	f := provisionStartupFixture(t)
	if err := operations.RunMigration(t.Context(), io.Discard, "apply", f.connection(t, f.owner, f.schema), f.schema); err != nil {
		t.Fatal(err)
	}
	f.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+f.schema+" TO "+f.login)
	stack := diagnosticsStack{fixture: f, dsn: f.connection(t, f.login, f.schema), tokens: map[string]string{}}
	stack.compose(t, stack.dsn, options)
	return stack
}

func (s *diagnosticsStack) compose(t *testing.T, configuredURL string, options diagnoseOptions) {
	t.Helper()
	hash, err := diagnosticsVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []map[string]any{
		{"id": "admin", "username": "administrator", "display_name": "Administrator", "bcrypt": string(hash), "enabled": true, "access_level": 90},
		{"id": "manager", "username": "manager", "display_name": "Manager", "bcrypt": string(hash), "enabled": true, "access_level": 70},
		{"id": "reporter", "username": "reporter", "display_name": "Reporter", "bcrypt": string(hash), "enabled": true},
	}
	raw, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "accounts.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := readAccounts(file)
	if err != nil {
		t.Fatalf("read account file with access_level: %v", err)
	}
	sessions, err := identity.New(read, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pool, err := openReadyDatabase(ctx, s.dsn, s.fixture.schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	handler := web.New(sessions, diagnosticsAuthority, "https://"+diagnosticsAuthority)
	attachDiagnostics(handler, pool, sessions, configuredURL, s.fixture.schema, options)
	s.handler, s.sessions = handler, sessions
	for _, username := range []string{"administrator", "manager", "reporter"} {
		token, accepted, err := sessions.Begin(username, diagnosticsPassword, "")
		if err != nil || !accepted {
			t.Fatalf("start %s session: %v", username, err)
		}
		s.tokens[username] = token
	}
}

func serve(handler http.Handler, method, path, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://"+diagnosticsAuthority+path, nil)
	if token != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func (s diagnosticsStack) page(t *testing.T, path string) string {
	t.Helper()
	response := serve(s.handler, http.MethodGet, path, s.tokens["administrator"])
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status %d", path, response.Code)
	}
	return response.Body.String()
}

func (s diagnosticsStack) env(dsn string) func(string) string {
	return func(name string) string {
		switch name {
		case "MANTIS_PILOT_DATABASE_URL":
			return dsn
		case "MANTIS_APPLICATION_SCHEMA":
			return s.fixture.schema
		}
		return ""
	}
}

func (s diagnosticsStack) command(t *testing.T, options diagnoseOptions, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	status := runDiagnose(args, s.env(s.dsn), &out, options)
	return status, out.String()
}

var pageCheckRow = regexp.MustCompile(`<tr class="check" data-family="([^"]*)" data-status="([^"]*)"><td>([^<]*)</td>`)

// checkTuple is one shown check: status, family and name.
type checkTuple struct{ status, family, name string }

func pageChecks(body string) []checkTuple {
	var rows []checkTuple
	for _, match := range pageCheckRow.FindAllStringSubmatch(body, -1) {
		rows = append(rows, checkTuple{match[2], match[1], strings.ReplaceAll(match[3], "&#39;", "'")})
	}
	return rows
}

func commandChecks(output string) ([]checkTuple, string) {
	var rows []checkTuple
	verdict := ""
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Split(line, "\t")
		switch {
		case len(fields) == 3 && fields[0] == "VERDICT":
			verdict = fields[1]
		case len(fields) == 4 && fields[0] != "DETAIL":
			rows = append(rows, checkTuple{fields[0], fields[1], fields[2]})
		}
	}
	return rows, verdict
}

var pageVerdict = regexp.MustCompile(`id="check-notice-(failed|warnings|passed)"`)

func verdictOf(body string) string {
	match := pageVerdict.FindStringSubmatch(body)
	if match == nil {
		return ""
	}
	return match[1]
}

// TestCase 015bd11a-2332-4139-b9b7-3edc3d00fe34
func TestDiagnoseCommandMatchesCheckInstallation(t *testing.T) {
	for _, tc := range []struct {
		name, version, verdict string
		status                 int
		break_                 string
	}{
		{name: "passed", version: "16.4", verdict: "passed", status: 0},
		{name: "warnings", version: "18.1", verdict: "warnings", status: 0},
		{name: "failed", version: "16.4", verdict: "failed", status: 1, break_: "UPDATE %s.schema_migrations SET checksum=repeat('0',64) WHERE version=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := fixtureOptions(tc.version)
			stack := newDiagnosticsStack(t, options)
			if tc.break_ != "" {
				stack.fixture.exec(t, fmt.Sprintf(tc.break_, stack.fixture.schema))
			}
			for _, mode := range []struct {
				args  []string
				query string
			}{
				{nil, ""},
				{[]string{"--passed"}, "?show_all=1&show_errors=0"},
				{[]string{"--verbose"}, "?show_all=0&show_errors=1"},
				{[]string{"--passed", "--verbose"}, "?show_all=1&show_errors=1"},
			} {
				// UR-294-0 c:d18d306c the same checks and verdict as Check Installation.
				status, output := stack.command(t, options, append([]string{"diagnose"}, mode.args...)...)
				rows, verdict := commandChecks(output)
				page := stack.page(t, checkPath+mode.query)
				if want := pageChecks(page); len(want) == 0 && slices.Contains(mode.args, "--passed") || !slices.Equal(rows, want) {
					t.Fatalf("%v rows = %v\npage rows = %v", mode.args, rows, want)
				}
				// UR-294-0 c:d18d306c exit 0 for passed or warnings, nonzero for failed.
				if verdict != tc.verdict || verdictOf(page) != tc.verdict || status != tc.status {
					t.Fatalf("%v verdict %q page %q exit %d; want %s exit %d", mode.args, verdict, verdictOf(page), status, tc.verdict, tc.status)
				}
				passing := slices.ContainsFunc(rows, func(r checkTuple) bool { return r.status == "PASS" })
				if passing != slices.Contains(mode.args, "--passed") {
					t.Fatalf("%v shows passing checks: %t", mode.args, passing)
				}
				detail := strings.Contains(output, "DETAIL\t")
				if wantDetail := tc.verdict != "passed" && slices.Contains(mode.args, "--verbose"); detail != wantDetail {
					t.Fatalf("%v shows error detail: %t\n%s", mode.args, detail, output)
				}
			}
		})
	}
	stack := diagnosticsStack{}
	if status, _ := stack.command(t, diagnoseOptions{}, "diagnose", "--unknown"); status == 0 {
		t.Fatal("an unknown flag exited 0")
	}

	// UR-294-0 c:d18d306c the built artifact runs the command, not the HTTPS server.
	stack = newDiagnosticsStack(t, diagnoseOptions{})
	artifact := buildStartupArtifact(t)
	command := exec.CommandContext(t.Context(), artifact.binary, "diagnose", "--passed")
	command.Env = append(os.Environ(), "MANTIS_PILOT_DATABASE_URL="+stack.dsn, "MANTIS_APPLICATION_SCHEMA="+stack.fixture.schema)
	output, err := command.Output()
	rows, verdict := commandChecks(string(output))
	if err != nil || verdict == "" || verdict == "failed" || len(rows) == 0 {
		t.Fatalf("artifact diagnose: %v verdict %q\n%s", err, verdict, output)
	}
}

var installationRow = regexp.MustCompile(`<tr><th>([^<]*)</th><td>([^<]*)</td></tr>`)

func pageFacts(body string) [][2]string {
	var facts [][2]string
	for _, match := range installationRow.FindAllStringSubmatch(body, -1) {
		facts = append(facts, [2]string{match[1], match[2]})
	}
	return facts
}

func commandFacts(output string) [][2]string {
	var facts [][2]string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		label, value, found := strings.Cut(line, ": ")
		if found {
			facts = append(facts, [2]string{label, value})
		}
	}
	return facts
}

func fixtureBuild(revision, modified string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		info, ok := debug.ReadBuildInfo()
		if !ok {
			return nil, false
		}
		copied := *info
		copied.Settings = nil
		if revision != "" {
			copied.Settings = append(copied.Settings, debug.BuildSetting{Key: "vcs.revision", Value: revision}, debug.BuildSetting{Key: "vcs.modified", Value: modified})
		}
		return &copied, true
	}
}

var pageFactLabels = []string{"Build revision", "Build modified", "Go runtime version", "Database driver version", "PostgreSQL server version", "Migration version"}

// TestCase 799e0b40-751b-47aa-89c0-2369b4c7ace8
func TestDiagnoseInfoShowsPageFactsWithSchemaAndArtifact(t *testing.T) {
	options := diagnoseOptions{buildInfo: fixtureBuild("0123456789abcdef0123456789abcdef01234567", "true"),
		executable: func() (string, error) { return "/srv/mantis/bin/mantis-fixture", nil }}
	stack := newDiagnosticsStack(t, options)
	status, output := stack.command(t, options, "diagnose", "info")
	page := pageFacts(stack.page(t, installationPagePath))
	// UR-295-0 c:83d9db19 the facts of Installation Information plus the schema and the artifact path.
	want := append(slices.Clone(page), [2]string{"Application schema", stack.fixture.schema}, [2]string{"Artifact path", "/srv/mantis/bin/mantis-fixture"})
	if got := commandFacts(output); status != 0 || !slices.Equal(got, want) {
		t.Fatalf("exit %d facts = %v\nwant %v", status, got, want)
	}
	values := map[string]string{}
	for _, fact := range page {
		values[fact[0]] = fact[1]
	}
	var serverVersion string
	if err := stack.fixture.admin.QueryRow(t.Context(), "SHOW server_version").Scan(&serverVersion); err != nil {
		t.Fatal(err)
	}
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	latest := strconv.Itoa(packaged.Steps[len(packaged.Steps)-1].Version)
	if values["Build revision"] != "0123456789abcdef0123456789abcdef01234567" || values["Build modified"] != "yes" ||
		!strings.HasPrefix(values["Go runtime version"], "go1.") || values["Database driver version"] != "pgx v5.7.6" ||
		values["PostgreSQL server version"] != serverVersion || values["Migration version"] != latest {
		t.Fatalf("facts = %v", values)
	}
}

// TestCase 69190ea0-a196-4b95-a48a-b44d01b44b88
func TestInstallationMetadataAllowlist(t *testing.T) {
	options := diagnoseOptions{buildInfo: fixtureBuild("", ""),
		executable: func() (string, error) { return "/srv/mantis/bin/mantis-fixture", nil }}
	stack := newDiagnosticsStack(t, options)
	const password = "metadata-password-marker"
	stack.fixture.exec(t, "ALTER ROLE "+stack.fixture.login+" PASSWORD '"+password+"'")
	withPassword, err := url.Parse(stack.dsn)
	if err != nil {
		t.Fatal(err)
	}
	withPassword.User = url.UserPassword(stack.fixture.login, password)
	stack.dsn = withPassword.String()
	stack.compose(t, stack.dsn, options)

	body := stack.page(t, installationPagePath)
	facts := pageFacts(body)
	var labels []string
	for _, fact := range facts {
		labels = append(labels, fact[0])
		// SR-356-0 c:6bb8eeab no file path on the page.
		if strings.Contains(fact[1], "/") {
			t.Fatalf("page fact %s shows a path: %q", fact[0], fact[1])
		}
	}
	// SR-356-0 c:6bb8eeab exactly the scenario's fields; revision unknown without a build revision.
	if !slices.Equal(labels, pageFactLabels) || facts[0][1] != "unknown" {
		t.Fatalf("page facts = %v", facts)
	}
	if strings.Count(body, "<th>") != len(pageFactLabels) {
		t.Fatal("the page shows a field outside the allowlist")
	}
	status, output := stack.command(t, options, "diagnose", "info")
	var commandLabels []string
	for _, fact := range commandFacts(output) {
		commandLabels = append(commandLabels, fact[0])
	}
	if status != 0 || !slices.Equal(commandLabels, append(slices.Clone(pageFactLabels), "Application schema", "Artifact path")) ||
		len(strings.Split(strings.TrimSpace(output), "\n")) != 8 {
		t.Fatalf("command facts = %q", output)
	}
	// SR-356-0 c:6bb8eeab no database user, password, host or connection URL in either.
	host := withPassword.Hostname()
	for _, text := range []string{body, output} {
		for _, secret := range []string{stack.fixture.login, password, host, ":" + withPassword.Port(), stack.dsn, "postgresql://"} {
			if strings.Contains(text, secret) {
				t.Fatalf("metadata exposes %q", secret)
			}
		}
	}
}

var pageStoreRow = regexp.MustCompile(`<tr data-store="([^"]*)" data-status="([^"]*)"><td>[^<]*</td><td>([^<]*)</td></tr>`)

func pageStores(body string) [][2]string {
	var rows [][2]string
	for _, match := range pageStoreRow.FindAllStringSubmatch(body, -1) {
		rows = append(rows, [2]string{match[1], match[3]})
	}
	return rows
}

func commandStores(output string) [][2]string {
	var rows [][2]string
	for _, line := range strings.Split(output, "\n") {
		if fields := strings.Split(line, "\t"); len(fields) == 3 && fields[0] == "STORE" {
			rows = append(rows, [2]string{fields[1], fields[2]})
		}
	}
	return rows
}

func seedStores(t *testing.T, f startupFixture) {
	t.Helper()
	f.exec(t, "INSERT INTO "+f.schema+".projects (id, name, enabled, is_public) VALUES (gen_random_uuid(), 'One', true, true), (gen_random_uuid(), 'Two', true, false)")
	f.exec(t, "INSERT INTO "+f.schema+".issue_tags (legacy_tag_id, name) VALUES (1, 'alpha'), (2, 'beta'), (3, 'gamma')")
	f.exec(t, "INSERT INTO "+f.schema+".legacy_actor_aliases (legacy_actor_id, actor_id) VALUES (1, 'admin')")
}

// TestCase c1d7cee8-7577-4f12-af1c-33f821a0270d
func TestDiagnoseCountsMatchesDatabaseStatistics(t *testing.T) {
	stack := newDiagnosticsStack(t, diagnoseOptions{})
	seedStores(t, stack.fixture)
	// UR-296-0 c:90176aff the same stores and counts as Database Statistics.
	status, output := stack.command(t, diagnoseOptions{}, "diagnose", "counts")
	page := pageStores(stack.page(t, statisticsPath))
	if got := commandStores(output); status != 0 || len(got) != len(operations.CountedStores()) || !slices.Equal(got, page) {
		t.Fatalf("exit %d command stores = %v\npage stores = %v", status, got, page)
	}
	if !slices.Contains(page, [2]string{"issue_tags", "3"}) || !slices.Contains(page, [2]string{"projects", "2"}) {
		t.Fatalf("seeded counts absent: %v", page)
	}

	// UR-296-0 c:90176aff timed-out stores are listed the same and the command exits nonzero.
	limited := diagnoseOptions{countsLimit: 500 * time.Millisecond}
	stack.compose(t, stack.dsn, limited)
	lock, err := stack.fixture.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(t.Context(), "LOCK TABLE "+stack.fixture.schema+".projects IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	status, output = stack.command(t, limited, "diagnose", "counts")
	page = pageStores(stack.page(t, statisticsPath))
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := commandStores(output)
	if status == 0 || !slices.Contains(got, [2]string{"projects", "timed out"}) || !slices.Contains(page, [2]string{"projects", "timed out"}) ||
		!slices.Contains(got, [2]string{"schema_migrations", "timed out"}) || !slices.Contains(page, [2]string{"issues", "0"}) {
		t.Fatalf("exit %d command = %v\npage = %v", status, got, page)
	}
}

// TestCase e59c1510-95fd-45f7-bae6-63b7395270bf
func TestStoreCountsReportFailedStoreAndExitNonzero(t *testing.T) {
	stack := newDiagnosticsStack(t, diagnoseOptions{})
	seedStores(t, stack.fixture)
	f := stack.fixture
	f.exec(t, "REVOKE SELECT ON "+f.schema+".issue_tags FROM "+f.login)
	f.exec(t, "DROP TABLE "+f.schema+".workspace_named_filters CASCADE")
	// SR-357-0 c:5892dc0f missing or unreadable stores fail by name; every other count is still listed.
	status, output := stack.command(t, diagnoseOptions{}, "diagnose", "counts")
	page := pageStores(stack.page(t, statisticsPath))
	for _, rows := range [][][2]string{commandStores(output), page} {
		if len(rows) != len(operations.CountedStores()) {
			t.Fatalf("listed stores = %v", rows)
		}
		for _, row := range rows {
			failedStore := row[0] == "issue_tags" || row[0] == "workspace_named_filters"
			if failedStore != (row[1] == "failed") {
				t.Fatalf("store %s = %s", row[0], row[1])
			}
		}
		if !slices.Contains(rows, [2]string{"legacy_actor_aliases", "1"}) || !slices.Contains(rows, [2]string{"projects", "2"}) {
			t.Fatalf("later counts not listed after a failure: %v", rows)
		}
	}
	if status == 0 {
		t.Fatal("mantis diagnose counts exited 0 with a failed store")
	}
}

// TestCase ef4cc35c-960a-4d97-aa42-f39512ba773c
func TestReadinessRouteAnswersReadyOrNotReady(t *testing.T) {
	stack := newDiagnosticsStack(t, fixtureOptions("9.1.24"))
	probe := func(method string) *httptest.ResponseRecorder {
		return serve(stack.handler, method, "/readyz", "")
	}
	expect := func(t *testing.T, response *httptest.ResponseRecorder, status int, body string) {
		t.Helper()
		if response.Code != status || response.Body.String() != body {
			t.Fatalf("readyz = %d %q; want %d %q", response.Code, response.Body.String(), status, body)
		}
	}
	// SR-355-0 c:49b23ba7 no session needed; ready when the startup readiness checks pass,
	// whatever the PostgreSQL version rows and the configuration family say.
	expect(t, probe(http.MethodGet), http.StatusOK, "ready")
	bad, _ := url.Parse(stack.dsn)
	q := bad.Query()
	q.Del("search_path")
	bad.RawQuery = q.Encode()
	stack.compose(t, bad.String(), fixtureOptions("9.1.24"))
	expect(t, probe(http.MethodGet), http.StatusOK, "ready")

	// SR-355-0 c:49b23ba7 another method answers 405 with Allow: GET.
	if response := probe(http.MethodPost); response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET" {
		t.Fatalf("POST /readyz = %d Allow %q", response.Code, response.Header().Get("Allow"))
	}
	// SR-355-0 c:49b23ba7 a failing readiness check answers 503 not ready, naming nothing.
	f := stack.fixture
	f.exec(t, "REVOKE SELECT ON "+f.schema+".issues FROM "+f.login)
	expect(t, probe(http.MethodGet), http.StatusServiceUnavailable, "not ready")
	f.exec(t, "GRANT SELECT ON "+f.schema+".issues TO "+f.login)
	expect(t, probe(http.MethodGet), http.StatusOK, "ready")

	// SR-355-0 c:49b23ba7 a check that does not pass within 2 seconds answers not ready.
	lock, err := f.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(t.Context(), "LOCK TABLE "+f.schema+".schema_migrations IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	response := probe(http.MethodGet)
	elapsed := time.Since(started)
	if err := lock.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, response, http.StatusServiceUnavailable, "not ready")
	if elapsed < 1900*time.Millisecond || elapsed > 3*time.Second {
		t.Fatalf("blocked readiness answered after %s; want the 2-second limit", elapsed)
	}

	// SR-355-0 c:49b23ba7 without a database configured: ready.
	hash, _ := diagnosticsVerifier()
	sessions, err := identity.New([]identity.Account{{ID: "a", Username: "a", Verifier: string(hash), Enabled: true}}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	plain := web.New(sessions, diagnosticsAuthority, "https://"+diagnosticsAuthority)
	expect(t, serve(plain, http.MethodGet, "/readyz", ""), http.StatusOK, "ready")
}
