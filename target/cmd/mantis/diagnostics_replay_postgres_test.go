package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"

	"mantisbtmodern.local/pilot/internal/operations"
)

// The legacy capture is observation-a.json of
// mantisbt_modern/docs/showcase/legacy-integration-operations-capture/diagnostics,
// byte-identical to observation-b.json (SHA-256 34da5779...889600), taken at
// legacy 3c2f93d64fee9783154415b1aee99f733818601e on PHP 8.3.37 and PostgreSQL 16.16.
//
// Normalizations (EC-7):
//   - Families: legacy check families map to Go families by legacyFamilies;
//     PHP, Paths, Webservice, Cryptography, Internationalization, Localization,
//     Email, Anonymous access, Display, Custom Fields and Plugins have no Go
//     counterpart and are excluded.
//   - Verdict: the three-state verdict compares as is. The legacy warnings-only
//     baseline compares with a Go run whose reported PostgreSQL version is 18.1
//     (outside the support table, so it warns and counts as supported), set
//     through the server version seam; the date is fixed at 2026-12-07.
//   - Rows: legacy row texts differ from Go, and the legacy warning and failure
//     rows of a mode mostly belong to excluded families (PHP, Paths, Email); the
//     comparison is the verdict class and whether a mode shows passing rows, not
//     the text or number of rows.
//   - Gating: the legacy invalid move category (a Configuration failure) compares
//     with a Go Configuration failure (a runtime URL without the application
//     search_path); both stop every later mapped family.
//   - Verbose: legacy verbose_detail_rows counts PHP runtime errors, which Go has
//     no counterpart for; the compared property is that the verbose control keeps
//     the rows and verdict of the passed-tests mode.
//   - The legacy Email-only failure (email_only_failure) is excluded with the Email family.
//   - Refusals: legacy System Utilities has no Go route; the three other routes
//     compare. The legacy statistics form is POST; the Go route is GET.
//   - Counts: legacy lists the ADOdb catalog and checks each count against an
//     independent PostgreSQL query; Go lists the allowlisted stores, and each
//     count is checked against an independent query by the fixture superuser.
var legacyFamilies = map[string]string{"Database": "Database", "Configuration": "Configuration", "Attachments": "Attachments"}

var goFamilies = map[string]string{
	operations.FamilyConfiguration: "Configuration",
	operations.FamilyDatabase:       "Database", operations.FamilySchema: "Database", operations.FamilyLedger: "Database",
	operations.FamilyRuntime: "Database", operations.FamilyStores: "Database",
	operations.FamilyAttachments: "Attachments",
}

type legacyCheckMode struct {
	FailedChecks  []string       `json:"failed_checks"`
	ResultCounts  map[string]int `json:"result_counts"`
	Sections      []string       `json:"sections"`
	Verdict       string         `json:"verdict"`
	WarningChecks []string       `json:"warning_checks"`
}

type legacyDiagnostics struct {
	Reference string                     `json:"legacy_reference"`
	Checks    map[string]legacyCheckMode `json:"check_installation"`
	Counts    map[string]int64           `json:"database_counts_verified_against_postgresql"`
	Refusals  map[string]int             `json:"reporter_refusals"`
	Routes    map[string]string          `json:"routes"`
}

func readLegacyDiagnostics(t *testing.T) legacyDiagnostics {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy_diagnostics.json")
	if err != nil {
		t.Fatal(err)
	}
	var legacy legacyDiagnostics
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Reference != "3c2f93d64fee9783154415b1aee99f733818601e" || len(legacy.Checks) != 5 || len(legacy.Counts) != 31 {
		t.Fatal("unexpected legacy diagnostics capture")
	}
	return legacy
}

// normalizedMode is one Check Installation mode after normalization.
type normalizedMode struct {
	Verdict      string
	Passing      bool
	StoppedAfter string // the mapped family after which nothing ran; "" when every mapped family ran
}

type checkObservation struct {
	Modes            map[string]normalizedMode
	VerboseKeepsRows bool
	RefusalStatus    map[string]int
}

var comparedModes = []string{"default", "show_passed", "show_passed_and_verbose", "early_configuration_failure"}

func normalizeLegacy(legacy legacyDiagnostics) checkObservation {
	observation := checkObservation{Modes: map[string]normalizedMode{}, RefusalStatus: map[string]int{}}
	full := legacy.Checks["show_passed"].Sections
	for _, name := range comparedModes {
		mode := legacy.Checks[name]
		normalized := normalizedMode{Verdict: mode.Verdict, Passing: mode.ResultCounts["PASS"] > 0}
		if len(mode.Sections) < len(full) {
			normalized.StoppedAfter = legacyFamilies[mode.Sections[len(mode.Sections)-1]]
		}
		observation.Modes[name] = normalized
	}
	passed, verbose := legacy.Checks["show_passed"], legacy.Checks["show_passed_and_verbose"]
	observation.VerboseKeepsRows = passed.Verdict == verbose.Verdict && fmt.Sprint(passed.ResultCounts) == fmt.Sprint(verbose.ResultCounts) &&
		slices.Equal(passed.WarningChecks, verbose.WarningChecks) && slices.Equal(passed.FailedChecks, verbose.FailedChecks)
	for route, path := range map[string]string{"checks": "/admin/check/index.php", "statistics": "/admin/db_stats.php", "admin_landing": "/admin/index.php"} {
		observation.RefusalStatus[route] = legacy.Refusals[path]
	}
	return observation
}

func normalizePage(body string) normalizedMode {
	rows := pageChecks(body)
	mode := normalizedMode{Verdict: verdictOf(body)}
	notRun := map[string]bool{}
	for _, row := range rows {
		switch row.status {
		case "PASS":
			mode.Passing = true
		case "FAIL", "TIMED OUT":
			mode.StoppedAfter = goFamilies[row.family]
		case "NOT RUN":
			notRun[goFamilies[row.family]] = true
		}
	}
	if mode.StoppedAfter != "" && !notRun["Attachments"] {
		// A failure that stops no later mapped family is not a stop.
		mode.StoppedAfter = ""
	}
	return mode
}

func observeGo(t *testing.T) checkObservation {
	t.Helper()
	options := fixtureOptions("18.1")
	stack := newDiagnosticsStack(t, options)
	observation := checkObservation{Modes: map[string]normalizedMode{}, RefusalStatus: map[string]int{}}
	for name, query := range map[string]string{"default": "", "show_passed": "?show_all=1&show_errors=0", "show_passed_and_verbose": "?show_all=1&show_errors=1"} {
		observation.Modes[name] = normalizePage(stack.page(t, checkPath+query))
	}
	observation.VerboseKeepsRows = slices.Equal(pageChecks(stack.page(t, checkPath+"?show_all=1&show_errors=0")), pageChecks(stack.page(t, checkPath+"?show_all=1&show_errors=1"))) &&
		verdictOf(stack.page(t, checkPath+"?show_all=1&show_errors=0")) == verdictOf(stack.page(t, checkPath+"?show_all=1&show_errors=1"))
	for route, path := range map[string]string{"checks": checkPath, "statistics": statisticsPath, "admin_landing": installationPagePath} {
		status := 0
		for _, user := range []string{"reporter", "manager"} {
			response := serve(stack.handler, http.MethodGet, path, stack.tokens[user])
			if status != 0 && response.Code != status {
				t.Fatalf("%s refused %s and %s differently", path, "reporter", user)
			}
			status = response.Code
		}
		observation.RefusalStatus[route] = status
	}
	// A configuration failure: the runtime URL does not select the application schema.
	bad, err := url.Parse(stack.dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := bad.Query()
	query.Del("search_path")
	bad.RawQuery = query.Encode()
	stack.compose(t, bad.String(), options)
	observation.Modes["early_configuration_failure"] = normalizePage(stack.page(t, checkPath+"?show_all=1&show_errors=0"))
	return observation
}

// compareCheckInstallation lists each compared field that differs.
func compareCheckInstallation(expected, observed checkObservation) []string {
	var differences []string
	for _, name := range comparedModes {
		want, got := expected.Modes[name], observed.Modes[name]
		for _, field := range []struct {
			name      string
			want, got any
		}{
			{"verdict", want.Verdict, got.Verdict}, {"passing", want.Passing, got.Passing}, {"stopped_after", want.StoppedAfter, got.StoppedAfter},
		} {
			if field.want != field.got {
				differences = append(differences, fmt.Sprintf("%s.%s: legacy %v, Go %v", name, field.name, field.want, field.got))
			}
		}
	}
	if expected.VerboseKeepsRows != observed.VerboseKeepsRows {
		differences = append(differences, fmt.Sprintf("verbose_keeps_rows: legacy %t, Go %t", expected.VerboseKeepsRows, observed.VerboseKeepsRows))
	}
	for _, route := range []string{"admin_landing", "checks", "statistics"} {
		if expected.RefusalStatus[route] != observed.RefusalStatus[route] {
			differences = append(differences, fmt.Sprintf("refusal.%s: legacy %d, Go %d", route, expected.RefusalStatus[route], observed.RefusalStatus[route]))
		}
	}
	return differences
}

// TestCase 366df2de-c788-4442-a496-66c3ca08f63c
func TestCheckInstallationReplayMatchesLegacyCapture(t *testing.T) {
	expected := normalizeLegacy(readLegacyDiagnostics(t))
	// UR-294-0 c:cec5aab5 Compared: verdict, suppressed passing rows, both controls, gating and refusals.
	if differences := compareCheckInstallation(expected, observeGo(t)); len(differences) != 0 {
		t.Fatalf("Check Installation differs from the legacy capture: %v", differences)
	}
}

// TestCase 451427b3-280c-42ab-b49a-7b0ac23795b2
func TestCheckInstallationBreakFailsComparatorOnVerdict(t *testing.T) {
	expected := normalizeLegacy(readLegacyDiagnostics(t))
	broken := expected.Modes["default"]
	broken.Verdict = "passed"
	expected.Modes["default"] = broken
	// UR-294-0 c:cec5aab5 changing the warnings verdict to passed fails the comparator on that field only.
	differences := compareCheckInstallation(expected, observeGo(t))
	if len(differences) != 1 || differences[0] != "default.verdict: legacy passed, Go warnings" {
		t.Fatalf("broken expectation gave %v; want only default.verdict", differences)
	}
}

type statisticsObservation struct {
	Displayed   map[string]string
	Independent map[string]int64
	Order       []string
	Refusal     int
}

func observeStatistics(t *testing.T) statisticsObservation {
	t.Helper()
	stack := newDiagnosticsStack(t, diagnoseOptions{})
	seedStores(t, stack.fixture)
	observation := statisticsObservation{Displayed: map[string]string{}, Independent: map[string]int64{}}
	for _, row := range pageStores(stack.page(t, statisticsPath)) {
		observation.Displayed[row[0]] = row[1]
		observation.Order = append(observation.Order, row[0])
	}
	for _, store := range operations.CountedStores() {
		var count int64
		if err := stack.fixture.admin.QueryRow(t.Context(), "SELECT count(*) FROM "+stack.fixture.schema+"."+store).Scan(&count); err != nil {
			t.Fatal(err)
		}
		observation.Independent[store] = count
	}
	observation.Refusal = serve(stack.handler, http.MethodGet, statisticsPath, stack.tokens["reporter"]).Code
	return observation
}

// compareStatistics lists each store whose displayed count differs from the expected count.
func compareStatistics(legacyRefusal int, expected map[string]int64, observed statisticsObservation) []string {
	var differences []string
	if !slices.Equal(observed.Order, operations.CountedStores()) {
		differences = append(differences, fmt.Sprintf("stores: %v", observed.Order))
	}
	for _, store := range operations.CountedStores() {
		if observed.Displayed[store] != strconv.FormatInt(expected[store], 10) {
			differences = append(differences, fmt.Sprintf("%s: independent %d, page %s", store, expected[store], observed.Displayed[store]))
		}
	}
	if observed.Refusal != legacyRefusal {
		differences = append(differences, fmt.Sprintf("refusal: legacy %d, Go %d", legacyRefusal, observed.Refusal))
	}
	return differences
}

// TestCase 69939225-4de6-4b9b-a0b5-6fb35a4de3ff
func TestDatabaseStatisticsReplayMatchesIndependentCounts(t *testing.T) {
	legacy := readLegacyDiagnostics(t)
	observed := observeStatistics(t)
	// UR-296-0 c:637d9cd4 Compared: every displayed count equals an independent query, as in the legacy capture.
	if differences := compareStatistics(legacy.Refusals["/admin/db_stats.php"], observed.Independent, observed); len(differences) != 0 {
		t.Fatalf("Database Statistics differs: %v", differences)
	}
	if observed.Independent["issue_tags"] != 3 || observed.Independent["projects"] != 2 {
		t.Fatal("seeded fixture rows are absent")
	}
}

// TestCase 11df3404-6559-4f73-b2b3-ba45726f17b5
func TestDatabaseStatisticsBreakFailsComparatorOnCount(t *testing.T) {
	legacy := readLegacyDiagnostics(t)
	observed := observeStatistics(t)
	expected := map[string]int64{}
	for store, count := range observed.Independent {
		expected[store] = count
	}
	expected["issue_tags"]++
	// UR-296-0 c:637d9cd4 changing one expected count fails the comparator on that store only.
	differences := compareStatistics(legacy.Refusals["/admin/db_stats.php"], expected, observed)
	if len(differences) != 1 || differences[0] != "issue_tags: independent 4, page 3" {
		t.Fatalf("broken expectation gave %v; want only issue_tags", differences)
	}
}
