package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/operations"
)

type fakeDiagnostics struct {
	report       operations.CheckReport
	installation operations.Installation
	counts       operations.CountReport
	reads        atomic.Int32
}

func (f *fakeDiagnostics) RunChecks(context.Context) operations.CheckReport {
	f.reads.Add(1)
	return f.report
}

func (f *fakeDiagnostics) Installation(context.Context) operations.Installation {
	f.reads.Add(1)
	return f.installation
}

func (f *fakeDiagnostics) CountStores(context.Context) operations.CountReport {
	f.reads.Add(1)
	return f.counts
}

type fakeAuthority struct {
	sessions *identity.Service
	err      error
}

func (f fakeAuthority) Administrator(_ context.Context, actorID string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.sessions.Administrator(actorID), nil
}

type fixedReadiness bool

func (r fixedReadiness) Ready() bool { return bool(r) }

type diagnosticsFixture struct {
	server        *Server
	sessions      *identity.Service
	reader        *fakeDiagnostics
	administrator string
	manager       string
}

func diagnosticsAccounts(t *testing.T) []identity.Account {
	t.Helper()
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	return []identity.Account{
		{ID: "actor-admin", Username: "administrator", Verifier: string(hash), Enabled: true, AccessLevel: json.RawMessage("90")},
		{ID: "actor-manager", Username: "manager", Verifier: string(hash), Enabled: true, AccessLevel: json.RawMessage("70")},
		{ID: "actor-plain", Username: "plain", Verifier: string(hash), Enabled: true},
		{ID: "actor-disabled-admin", Username: "disabled-admin", Verifier: string(hash), AccessLevel: json.RawMessage("90")},
	}
}

func newDiagnosticsFixture(t *testing.T, authorityErr error) diagnosticsFixture {
	t.Helper()
	sessions, err := identity.New(diagnosticsAccounts(t), func() time.Time { return time.Unix(1_800_000_000, 0) })
	if err != nil {
		t.Fatal(err)
	}
	server := New(sessions, testAuthority, testOrigin)
	reader := &fakeDiagnostics{}
	server.AttachDiagnostics(fakeAuthority{sessions: sessions, err: authorityErr}, reader)
	begin := func(username string) string {
		token, accepted, err := sessions.Begin(username, testPassword, "")
		if err != nil || !accepted {
			t.Fatalf("start %s session: %t %v", username, accepted, err)
		}
		return token
	}
	return diagnosticsFixture{server: server, sessions: sessions, reader: reader,
		administrator: begin("administrator"), manager: begin("manager")}
}

var checkRow = regexp.MustCompile(`<tr class="check" data-family="([^"]*)" data-status="([^"]*)"><td>([^<]*)</td><td>([^<]*)</td>`)

type pageRow struct{ family, status, name, value string }

func checkRows(body string) []pageRow {
	var rows []pageRow
	for _, match := range checkRow.FindAllStringSubmatch(body, -1) {
		rows = append(rows, pageRow{match[1], match[2], match[3], match[4]})
	}
	return rows
}

const (
	failedSentence   = "Some tests failed. Please review, correct them and run the checks again before using MantisBT."
	warningsSentence = "Some warnings were encountered. Please review and consider correcting these warnings before using MantisBT."
	passedSentence   = "All tests passed."
)

func mixedReport() operations.CheckReport {
	return operations.CheckReport{Verdict: operations.VerdictFailed, Results: []operations.CheckResult{
		{Family: operations.FamilyConfiguration, Name: operations.CheckSchemaSetting, Status: operations.StatusPass},
		{Family: operations.FamilyDatabase, Name: operations.CheckServerVersion, Status: operations.StatusInfo, Value: "18.1"},
		{Family: operations.FamilyDatabase, Name: operations.CheckSupportInformation, Status: operations.StatusWarn, Detail: "Release information for version 18 is not available."},
		{Family: operations.FamilyLedger, Name: operations.CheckLedger, Status: operations.StatusFail, Category: operations.CategoryLedger, Detail: "migration 1 checksum or filename differs from the ledger"},
		{Family: operations.FamilyRuntime, Name: operations.CheckRuntimeRole, Status: operations.StatusNotRun},
	}}
}

// TestCase 1cb7c359-6f0e-4f1d-8fe1-acb6ebc38506
func TestCheckInstallationPageShowsVerdictAndControls(t *testing.T) {
	f := newDiagnosticsFixture(t, nil)
	f.reader.report = mixedReport()
	page := func(query string) string {
		t.Helper()
		response := visit(f.server, http.MethodGet, checkInstallationPath+query, "", f.administrator, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("Check Installation%s: status %d", query, response.Code)
		}
		return response.Body.String()
	}

	// UR-294-0 c:cec5aab5 failed checks and warnings with family and name; passing rows suppressed.
	body := page("")
	want := []pageRow{
		{operations.FamilyDatabase, "WARN", operations.CheckSupportInformation, "WARN"},
		{operations.FamilyLedger, "FAIL", operations.CheckLedger, "FAIL"},
		{operations.FamilyRuntime, "NOT RUN", operations.CheckRuntimeRole, "NOT RUN"},
	}
	if got := checkRows(body); !slices.Equal(got, want) {
		t.Fatalf("default rows = %v, want %v", got, want)
	}
	if !strings.Contains(body, `id="check-notice-failed"`) || !strings.Contains(body, failedSentence) {
		t.Fatal("failed verdict sentence is absent")
	}
	if strings.Contains(body, "checksum or filename differs") {
		t.Fatal("error detail shown without verbose error messages")
	}
	if !strings.Contains(body, `href="/workspace/admin/check?show_all=1&amp;show_errors=0">Show passed tests</a>`) ||
		!strings.Contains(body, `href="/workspace/admin/check?show_all=0&amp;show_errors=1">Show verbose error messages</a>`) {
		t.Fatal("verbosity controls are absent")
	}

	// UR-294-0 c:cec5aab5 Show passed tests adds the passing checks only.
	passed := page("?show_all=1&show_errors=0")
	if got := checkRows(passed); len(got) != 5 || got[0] != (pageRow{operations.FamilyConfiguration, "PASS", operations.CheckSchemaSetting, "PASS"}) ||
		got[1] != (pageRow{operations.FamilyDatabase, "INFO", operations.CheckServerVersion, "18.1"}) {
		t.Fatalf("show passed rows = %v", got)
	}
	if strings.Contains(passed, "checksum or filename differs") || !strings.Contains(passed, `>Hide passed tests</a>`) {
		t.Fatal("Show passed tests also switched error detail")
	}

	// UR-294-0 c:cec5aab5 Show verbose error messages adds error detail only.
	verbose := page("?show_all=0&show_errors=1")
	if !strings.Contains(verbose, "migration 1 checksum or filename differs from the ledger") ||
		!strings.Contains(verbose, "Release information for version 18 is not available.") {
		t.Fatal("verbose error detail is absent")
	}
	if len(checkRows(verbose)) != 3 || !strings.Contains(verbose, `>Hide verbose error messages</a>`) {
		t.Fatal("Show verbose error messages also switched passing rows")
	}
	both := page("?show_all=1&show_errors=1")
	if len(checkRows(both)) != 5 || !strings.Contains(both, "checksum or filename differs") {
		t.Fatal("both controls together do not show passing rows and detail")
	}

	// UR-294-0 c:cec5aab5 the warnings and passed verdict sentences.
	f.reader.report = operations.CheckReport{Verdict: operations.VerdictWarnings, Results: mixedReport().Results[:3]}
	if body := page(""); !strings.Contains(body, `id="check-notice-warnings"`) || !strings.Contains(body, warningsSentence) || strings.Contains(body, failedSentence) {
		t.Fatal("warnings verdict sentence is absent")
	}
	f.reader.report = operations.CheckReport{Verdict: operations.VerdictPassed, Results: mixedReport().Results[:1]}
	if body := page(""); !strings.Contains(body, `id="check-notice-passed"`) || !strings.Contains(body, passedSentence) || len(checkRows(body)) != 0 {
		t.Fatal("passed verdict sentence is absent or passing rows shown by default")
	}
}

// TestCase 2f41a78e-dbd7-440a-92cb-33ee9a7e2326
func TestDiagnosticsPagesAdmitOnlyAnAdministrator(t *testing.T) {
	paths := []string{installationPath, checkInstallationPath, databaseStatisticsPath}

	// SR-358-0 c:1117ed2f the level comes from the optional access_level field.
	sessions, err := identity.New(diagnosticsAccounts(t), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for actor, want := range map[string]bool{"actor-admin": true, "actor-manager": false, "actor-plain": false, "actor-disabled-admin": false, "unknown": false} {
		if got := sessions.Administrator(actor); got != want {
			t.Errorf("Administrator(%s) = %t, want %t", actor, got, want)
		}
	}
	hash, _ := fixtureVerifier()
	for _, level := range []string{"10", "25", "40", "55", "70", "90"} {
		if _, err := identity.New([]identity.Account{{ID: "a", Username: "a", Verifier: string(hash), Enabled: true, AccessLevel: json.RawMessage(level)}}, nil); err != nil {
			t.Errorf("access_level %s refused: %v", level, err)
		}
	}
	// SR-358-0 c:1117ed2f any other value, including 0 and null, refuses startup.
	for _, level := range []string{"0", "null", "91", "100", "-90", "90.0", "9e1", `"90"`, "true", "[]"} {
		if _, err := identity.New([]identity.Account{{ID: "a", Username: "a", Verifier: string(hash), Enabled: true, AccessLevel: json.RawMessage(level)}}, nil); err == nil {
			t.Errorf("access_level %s accepted", level)
		}
	}

	f := newDiagnosticsFixture(t, nil)
	f.reader.report = mixedReport()
	f.reader.installation = operations.Installation{Revision: "fixture-revision"}
	f.reader.counts = operations.CountReport{Stores: []operations.StoreCount{{Store: "issues", Count: 3, Status: operations.StoreCounted}}}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			// SR-358-0 c:1117ed2f signed out: redirect to sign-in.
			expectResponse(t, visit(f.server, http.MethodGet, path, "", "", nil), http.StatusSeeOther, signInPath)
			expectResponse(t, visit(f.server, http.MethodGet, path, "", "invalid-session", nil), http.StatusSeeOther, signInPath)
			// SR-358-0 c:1117ed2f not an Administrator: 403 before any diagnostic read.
			before := f.reader.reads.Load()
			refused := visit(f.server, http.MethodGet, path, "", f.manager, nil)
			if refused.Code != http.StatusForbidden || f.reader.reads.Load() != before {
				t.Fatalf("Manager: status %d, reads %d", refused.Code, f.reader.reads.Load()-before)
			}
			for _, marker := range []string{"fixture-revision", "issues", operations.CheckLedger, "Check Installation", "Database Statistics"} {
				if strings.Contains(refused.Body.String(), marker) {
					t.Fatalf("refusal shows diagnostic content %q", marker)
				}
			}
			admitted := visit(f.server, http.MethodGet, path, "", f.administrator, nil)
			if admitted.Code != http.StatusOK || f.reader.reads.Load() != before+1 {
				t.Fatalf("Administrator: status %d", admitted.Code)
			}
			if unsupported := visit(f.server, http.MethodPost, path, "", f.administrator, nil); unsupported.Code != http.StatusMethodNotAllowed || unsupported.Header().Get("Allow") != "GET" {
				t.Fatalf("POST: status %d Allow %q", unsupported.Code, unsupported.Header().Get("Allow"))
			}
		})
	}

	// SR-358-0 c:1117ed2f undetermined authority answers as /readyz does, with no other content.
	undetermined := newDiagnosticsFixture(t, errors.New("authority unavailable"))
	undetermined.reader.report = mixedReport()
	for ready, want := range map[bool]struct {
		status int
		body   string
	}{true: {http.StatusOK, "ready"}, false: {http.StatusServiceUnavailable, "not ready"}} {
		undetermined.server.AttachReadiness(fixedReadiness(ready))
		for _, path := range paths {
			response := visit(undetermined.server, http.MethodGet, path, "", undetermined.administrator, nil)
			if response.Code != want.status || response.Body.String() != want.body || undetermined.reader.reads.Load() != 0 {
				t.Fatalf("%s undetermined: %d %q reads %d", path, response.Code, response.Body.String(), undetermined.reader.reads.Load())
			}
		}
	}

	// SR-358-0 c:1117ed2f without a database configured the pages answer 404.
	plain, _ := fixtureServer(t)
	for _, path := range paths {
		if response := visit(plain, http.MethodGet, path, "", "", nil); response.Code != http.StatusNotFound {
			t.Fatalf("%s without a database: %d", path, response.Code)
		}
	}
}

// TestCase ff9db925-898f-49d4-9b9a-9ea5289c353a
func TestInstallationInformationPageShowsFacts(t *testing.T) {
	f := newDiagnosticsFixture(t, nil)
	f.reader.installation = operations.Installation{
		Revision: "0123456789abcdef", Modified: "no", GoVersion: "go1.25.6", DriverVersion: "pgx v5.7.6",
		ServerVersion: "16.4", MigrationVersion: "7", Schema: "secret_schema_name",
	}
	response := visit(f.server, http.MethodGet, installationPath, "", f.administrator, nil)
	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	// UR-295-0 c:90e4a9fc the six facts, with links to Check Installation and Database Statistics.
	for _, fact := range [][2]string{
		{"Build revision", "0123456789abcdef"}, {"Build modified", "no"}, {"Go runtime version", "go1.25.6"},
		{"Database driver version", "pgx v5.7.6"}, {"PostgreSQL server version", "16.4"}, {"Migration version", "7"},
	} {
		if !strings.Contains(body, "<tr><th>"+fact[0]+"</th><td>"+fact[1]+"</td></tr>") {
			t.Fatalf("fact %s = %s is absent", fact[0], fact[1])
		}
	}
	if !strings.Contains(body, `<a href="/workspace/admin/check">Check Installation</a>`) ||
		!strings.Contains(body, `<a href="/workspace/admin/statistics">Database Statistics</a>`) {
		t.Fatal("diagnostics links are absent")
	}
	if strings.Contains(body, "secret_schema_name") {
		t.Fatal("the page shows the operator-only schema name")
	}
}

var storeRow = regexp.MustCompile(`<tr data-store="([^"]*)" data-status="([^"]*)"><td>([^<]*)</td><td>([^<]*)</td></tr>`)

// TestCase 3eef16dd-6ebe-4854-a1fb-68d03b482431
func TestDatabaseStatisticsPageListsStoreCounts(t *testing.T) {
	f := newDiagnosticsFixture(t, nil)
	f.reader.counts = operations.CountReport{Stores: []operations.StoreCount{
		{Store: "issues", Count: 12, Status: operations.StoreCounted},
		{Store: "projects", Count: 0, Status: operations.StoreCounted},
		{Store: "issue_history", Status: operations.StoreTimedOut},
		{Store: "schema_migrations", Status: operations.StoreTimedOut},
	}}
	response := visit(f.server, http.MethodGet, databaseStatisticsPath, "", f.administrator, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	// UR-296-0 c:637d9cd4 each store with its count; stores not counted in time listed as timed out.
	var got [][4]string
	for _, match := range storeRow.FindAllStringSubmatch(response.Body.String(), -1) {
		got = append(got, [4]string{match[1], match[2], match[3], match[4]})
	}
	want := [][4]string{
		{"issues", "counted", "issues", "12"}, {"projects", "counted", "projects", "0"},
		{"issue_history", "timed out", "issue_history", "timed out"}, {"schema_migrations", "timed out", "schema_migrations", "timed out"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("store rows = %v, want %v", got, want)
	}
}

type countingCheck struct {
	calls, active, peak atomic.Int32
	release             chan struct{}
	started             chan struct{}
	once                sync.Once
}

func (c *countingCheck) check(ctx context.Context) error {
	c.calls.Add(1)
	active := c.active.Add(1)
	defer c.active.Add(-1)
	for {
		peak := c.peak.Load()
		if active <= peak || c.peak.CompareAndSwap(peak, active) {
			break
		}
	}
	c.once.Do(func() { close(c.started) })
	select {
	case <-c.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TestCase 90f55743-06cc-4ec5-953f-bb321121cbda
func TestConcurrentReadinessProbesShareOneCheck(t *testing.T) {
	server, _ := fixtureServer(t)
	check := &countingCheck{release: make(chan struct{}), started: make(chan struct{})}
	server.AttachReadiness(operations.NewReadinessProbe(check.check, 2*time.Second))

	// SR-355-0 c:49b23ba7 probes arriving while a check is in flight share its result.
	const probes = 20
	var wg sync.WaitGroup
	results := make(chan string, probes)
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	probe := func(ctx context.Context) {
		defer wg.Done()
		response := visit(server, http.MethodGet, readinessPath, "", "", func(r *http.Request) { *r = *r.WithContext(ctx) })
		results <- response.Body.String()
	}
	wg.Add(1)
	go probe(firstCtx)
	select {
	case <-check.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first probe did not start a readiness check")
	}
	// The first probe's client goes away; the shared check runs on its own context.
	cancelFirst()
	for i := 1; i < probes; i++ {
		wg.Add(1)
		go probe(context.Background())
	}
	time.Sleep(100 * time.Millisecond)
	close(check.release)
	wg.Wait()
	close(results)
	for body := range results {
		if body != "ready" {
			t.Fatalf("probe answered %q after the shared check passed", body)
		}
	}
	if calls, peak := check.calls.Load(), check.peak.Load(); calls != 1 || peak != 1 {
		t.Fatalf("concurrent probes ran %d checks, %d at once; want one shared check", calls, peak)
	}
	// A probe after the shared check finished runs a new check.
	if body := visit(server, http.MethodGet, readinessPath, "", "", nil).Body.String(); body != "ready" || check.calls.Load() != 2 {
		t.Fatalf("later probe: %q, %d checks", body, check.calls.Load())
	}
}
