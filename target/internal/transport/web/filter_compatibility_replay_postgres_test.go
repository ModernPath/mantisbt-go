package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

type replayValues map[string]any

// Pinned result IDs are numeric fixture labels. A comparison reads the actual
// target response and resolves each returned target identifier using the fixture
// namespace rather than comparing independent hard-coded target output.
func replayIssueIds(t *testing.T, db filterDB, path, session string) []int {
	t.Helper()
	page := visit(db.server, http.MethodGet, path, "", session, nil)
	if page.Code != 200 {
		t.Fatalf("replay URL %s returned %d %q", path, page.Code, page.Body.String())
	}
	ids := make([]int, 0)
	for _, id := range queueRowIDs(page.Body.String()) {
		ordinal, err := strconv.Atoi(id[len(id)-12:])
		if err != nil || workspaceFixtureID(ordinal) != id {
			t.Fatalf("no fixture identity for issue %s", id)
		}
		ids = append(ids, ordinal)
	}
	return ids
}

func replayCompare(expected, actual replayValues) error {
	var mismatch []string
	for label, want := range expected {
		if got, known := actual[label]; !known || !reflect.DeepEqual(want, got) {
			mismatch = append(mismatch, label)
		}
	}
	slices.Sort(mismatch)
	if len(mismatch) != 0 {
		return fmt.Errorf("legacy comparison differs at %s", strings.Join(mismatch, ", "))
	}
	return nil
}

func assertReplay(t *testing.T, expected, actual replayValues, label string, changed any) {
	t.Helper()
	if label == "" {
		if err := replayCompare(expected, actual); err != nil {
			t.Fatal(err)
		}
		return
	}
	expected[label] = changed
	err := replayCompare(expected, actual)
	want := "legacy comparison differs at " + label
	if err == nil || err.Error() != want {
		t.Fatalf("break = %v, want %q", err, want)
	}
}

func seedCoreSearch(t *testing.T, db filterDB) {
	t.Helper()
	db.issue(t, 701, firstActor, "Quartz synchronizes the workspace", "", "", "", "new", "public")
	db.issue(t, 702, firstActor, "Granite changes the workspace", "", "", "", "in-progress", "public")
	db.issue(t, 703, firstActor, "Quartz private reporter issue", "", "", "", "in-progress", "private")
	db.issue(t, 704, "fixture-owner", "Quartz hidden reporter issue", "", "", "", "new", "private")
	db.exec(t, "UPDATE issues SET sticky=true WHERE legacy_issue_id=703")
	db.exec(t, "UPDATE issues SET updated_at='2025-01-16' WHERE legacy_issue_id=701")
}

func replayTemporarySearch(t *testing.T, broken bool) {
	t.Helper()
	db := openConfiguredFilterDB(t, 2, true)
	seedCoreSearch(t, db)
	working := workspacePath + "?" + db.scope + "&view=working"
	db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Granite"}}), db.session)
	before := db.working(t).Search
	browse := db.search(t, db.session, "Quartz", "&status%5B%5D=10")
	print := db.search(t, db.session, "Quartz", "&status%5B%5D=10&print=1")
	printURL, _ := url.Parse(print)
	actual := replayValues{
		"working_before": before, "temporary_rows": replayIssueIds(t, db, browse, db.session),
		"temporary_reload":  replayIssueIds(t, db, browse, db.session),
		"print_destination": printURL.Path, "print_key": signatureValue(printURL.Query().Get("filter")),
		"print_rows": replayIssueIds(t, db, print, db.session), "working_after": db.working(t).Search,
		"working_rows_after":  replayIssueIds(t, db, working, db.session),
		"return_to_temporary": replayIssueIds(t, db, browse, db.session),
	}
	expected := replayValues{
		"working_before": "Granite", "temporary_rows": []int{701}, "temporary_reload": []int{701},
		"print_destination": printPath, "print_key": true, "print_rows": []int{701}, "working_after": "Granite",
		"working_rows_after": []int{702}, "return_to_temporary": []int{701},
	}
	label := ""
	if broken {
		label = "print_destination"
	}
	assertReplay(t, expected, actual, label, workspacePath)
}

// UR-94-0 replay 6ffe6088-a90e-41cd-9079-dc60d5369bc4 and break 0cc0f2cb-6e96-4564-af24-0d405d071fa7.
func TestLegacyTemporarySearchReplay(t *testing.T)      { replayTemporarySearch(t, false) }
func TestLegacyTemporarySearchReplayBreak(t *testing.T) { replayTemporarySearch(t, true) }

func replayWorkingFilter(t *testing.T, broken bool) {
	t.Helper()
	db := openConfiguredFilterDB(t, 2, false)
	seedCoreSearch(t, db)
	working := workspacePath + "?" + db.scope + "&view=working"
	altered := db.submit(t, db.action(t, working, db.session, "fresh",
		url.Values{"search": {"Quartz"}, "sort": {"id"}, "dir": {"ASC"}}), db.session)
	actual := replayValues{
		"stored":         db.working(t).Search,
		"working_result": replayIssueIds(t, db, working, db.session),
		"keyed_reopen":   replayIssueIds(t, db, altered, db.session),
	}
	source := db.config.Defaults(false)
	source.Search = "Quartz"
	source.Numbers["status"] = []int64{10}
	encoded, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	saved := "94100000-0000-4000-8000-000000000051"
	db.exec(t, `INSERT INTO workspace_named_filters (id,owner_id,scope,name,is_public,filter)
		VALUES ($1,$2,$3,'Own fixture',false,$4::jsonb)`, saved, firstActor, pilotProject, string(encoded))
	restored := db.submit(t, db.action(t, working, db.session, "restore",
		url.Values{"named_filter": {saved}}), db.session)
	actual["restore_owned"] = replayIssueIds(t, db, restored, db.session)

	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,10)", pilotProject, secondActor)
	forced := db.submit(t, db.action(t, working, db.otherSession, "fresh",
		url.Values{"search": {"Quartz"}, "status[]": {"10"}, "temporary": {"false"}}), db.otherSession)
	actual["forced_result"] = replayIssueIds(t, db, forced, db.otherSession)
	var rows int
	if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_working_filters WHERE actor_id=$1", secondActor).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	actual["forced_working_rows"] = rows
	forcedURL, _ := url.Parse(forced)
	actual["forced_key"] = signatureValue(forcedURL.Query().Get("filter"))
	expected := replayValues{
		"stored": "Quartz", "working_result": []int{701, 703}, "keyed_reopen": []int{701, 703},
		"restore_owned": []int{701}, "forced_result": []int{701}, "forced_working_rows": 0, "forced_key": true,
	}
	label := ""
	if broken {
		label = "forced_working_rows"
	}
	assertReplay(t, expected, actual, label, 1)
}

// UR-95-0 replay 4a91e80c-7ccc-41ec-be4f-26e6c3d5a2cc and break 95d94b14-f1db-4ad8-92db-488d58e700e6.
func TestLegacyWorkingFilterReplay(t *testing.T)      { replayWorkingFilter(t, false) }
func TestLegacyWorkingFilterReplayBreak(t *testing.T) { replayWorkingFilter(t, true) }

func replayTypedSearch(t *testing.T, broken bool) {
	t.Helper()
	db := openConfiguredFilterDB(t, 2, true)
	seedCoreSearch(t, db)
	working := workspacePath + "?" + db.scope + "&view=working"
	db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Granite"}}), db.session)
	path := searchFilterPath + "?" + db.scope
	search := func(query string) string {
		t.Helper()
		response := visit(db.server, http.MethodGet, path+query, "", db.session, filterNavigation)
		if response.Code != 303 {
			t.Fatalf("%s returned %d %s", query, response.Code, response.Body.String())
		}
		return response.Header().Get("Location")
	}
	actual := replayValues{
		"default_page": replayIssueIds(t, db, search(""), db.session),
		"recognized":   replayIssueIds(t, db, search("&search=Quartz&status%5B%5D=10&sort=invalid-column&dir=invalid"), db.session),
		"valid_hook":   replayIssueIds(t, db, search("&search=Quartz&status%5B%5D=10&pilotfilterprobe_match_none=1"), db.session),
		"invalid_hook": replayIssueIds(t, db, search("&search=Quartz&status%5B%5D=10&pilotfilterprobe_match_none=9"), db.session),
		"working":      db.working(t).Search,
	}
	malformed := visit(db.server, http.MethodGet, path+"&pilotfilterprobe_match_none=%XX", "", db.session, filterNavigation)
	actual["target_malformed_status"] = malformed.Code
	actual["target_malformed_body"] = malformed.Body.String()
	expected := replayValues{
		"default_page": []int{703, 701}, "recognized": []int{701}, "valid_hook": []int{},
		"invalid_hook": []int{701}, "working": "Granite", "target_malformed_status": 400,
		"target_malformed_body": "Invalid issue filter.\n",
	}
	label := ""
	if broken {
		label = "valid_hook"
	}
	assertReplay(t, expected, actual, label, []int{701})
}

// SR-128-0 replay 3d45940c-07bd-43f0-9225-7e63cc74fc78 and break 158f1e5a-2c51-4497-8ad1-b2957340e2be.
func TestLegacyTypedSearchReplay(t *testing.T)      { replayTypedSearch(t, false) }
func TestLegacyTypedSearchReplayBreak(t *testing.T) { replayTypedSearch(t, true) }

func replayWorkingState(t *testing.T, broken bool) {
	t.Helper()
	db := openConfiguredFilterDB(t, 2, true)
	seedCoreSearch(t, db)
	working := workspacePath + "?" + db.scope + "&view=working"
	submit := func(kind string, values url.Values) string {
		t.Helper()
		return db.submit(t, db.action(t, working, db.session, kind, values), db.session)
	}
	db.exec(t, "UPDATE project_categories SET name='Web application' WHERE id=$1", pilotCategory)
	submit("fresh", url.Values{"category_id[]": {"Web application"}, "status[]": {"10"},
		"search": {"Quartz"}, "sort": {"invalid-column"}, "dir": {"invalid"}})
	initial := db.working(t)
	submit("merge", url.Values{"search": {"Granite"}})
	merged := db.working(t)
	submit("generalize", url.Values{})
	generalized := db.working(t)
	saved := "94100000-0000-4000-8000-000000000061"
	def, err := json.Marshal(generalized)
	if err != nil {
		t.Fatal(err)
	}
	db.exec(t, `INSERT INTO workspace_named_filters (id,owner_id,scope,name,is_public,filter)
		VALUES ($1,$2,$3,'Own fixture',false,$4::jsonb)`, saved, firstActor, pilotProject, string(def))
	submit("reset", url.Values{})
	reset := db.working(t)
	submit("restore", url.Values{"named_filter": {saved}})
	restored := db.working(t)
	summary := submit("fresh", url.Values{"search": {"Quartz"}, "destination": {"summary"}})
	beforeTemp := db.working(t)
	print := submit("merge", url.Values{"search": {"Granite"}, "temporary": {"true"}, "destination": {"print"}})
	printURL, _ := url.Parse(print)
	summaryURL, _ := url.Parse(summary)
	malformedForm := db.action(t, working, db.session, "merge", url.Values{"per_page": {"x"}})
	malformed := visit(db.server, http.MethodPost, filterActionsPath, malformedForm, db.session, nil)
	actual := replayValues{
		"fresh_search": initial.Search, "fresh_category": initial.Strings["category_id"], "fresh_status": initial.Numbers["status"],
		"sort": initial.Sort, "merge_search": merged.Search, "merge_status": merged.Numbers["status"],
		"merge_category": merged.Strings["category_id"], "generalized_category": generalized.Strings["category_id"],
		"generalized_search": generalized.Search, "reset_search": reset.Search, "reset_status": reset.Numbers["status"],
		"restore_search": restored.Search, "restore_status": restored.Numbers["status"], "summary_destination": summaryURL.Path,
		"summary_key": summaryURL.Query().Has("filter"), "summary_working_search": beforeTemp.Search,
		"temporary_print_path": printURL.Path, "temporary_print_key": signatureValue(printURL.Query().Get("filter")),
		"temporary_print_working_unchanged": reflect.DeepEqual(beforeTemp, db.working(t)),
		"target_malformed_status":           malformed.Code, "target_malformed_body": malformed.Body.String(),
	}
	expected := replayValues{
		"fresh_search": "Quartz", "fresh_category": []string{"Web application"}, "fresh_status": []int64{10},
		"sort": []reporting.SortTerm{{Column: "last_updated"}}, "merge_search": "Granite", "merge_status": []int64{10},
		"merge_category": []string{"Web application"}, "generalized_category": []string{"0"}, "generalized_search": "Granite",
		"reset_search": "", "reset_status": []int64{0}, "restore_search": "Granite", "restore_status": []int64{10},
		"summary_destination": summaryPath, "summary_key": false, "summary_working_search": "Quartz",
		"temporary_print_path": printPath, "temporary_print_key": true, "temporary_print_working_unchanged": true,
		"target_malformed_status": 400, "target_malformed_body": "Invalid issue filter.\n",
	}
	label := ""
	if broken {
		label = "merge_category"
	}
	assertReplay(t, expected, actual, label, []string{"0"})
}

// SR-129-0 replay 31c3563f-67ca-4c64-9ecb-4939279ee93a and break 7ac8fd67-56b0-4a90-beb5-d48ed4b3f1e5.
func TestLegacyWorkingStateReplay(t *testing.T)      { replayWorkingState(t, false) }
func TestLegacyWorkingStateReplayBreak(t *testing.T) { replayWorkingState(t, true) }

func replayAdvancedSyntax(t *testing.T, broken bool) {
	t.Helper()
	db := openFilterDB(t)
	seedCoreSearch(t, db)
	db.exec(t, "UPDATE issues SET summary='Workspace synchronizes near Quartz', additional_information='Fixture AdditionalNeedle token' WHERE legacy_issue_id=702")
	db.exec(t, "UPDATE issues SET steps='Fixture StepNeedle token' WHERE legacy_issue_id=701")
	db.issue(t, 707, firstActor, "NoteFreeControl", "Synthetic no-note fixture", "", "", "new", "public")
	db.exec(t, `INSERT INTO issue_notes (issue_id, legacy_note_id, author_id, note, visibility)
		VALUES ($1,701,$3,'Fixture public lighthouse note','public'),
		       ($2,702,$3,'Fixture public bridge note','public'),
		       ($4,703,$3,'Fixture public river note','public'),
		       ($1,704,$3,'Fixture private vault note','private'),
		       ($1,7901,$3,'NoteAlpha','public'),
		       ($1,7902,$3,'NoteBeta','public'),
		       ($2,7903,$3,'NoteAlpha NoteBeta','public'),
		       ($2,7904,$5,'OwnPrivateSapphire','private'),
		       ($4,7905,$3,'OtherPrivateEmerald','private')`,
		workspaceFixtureID(701), workspaceFixtureID(702), secondActor, workspaceFixtureID(703), firstActor)

	working := workspacePath + "?" + db.scope + "&view=working"
	db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Quartz"}}), db.session)
	before := db.working(t)
	expected := replayValues{}
	actual := replayValues{}
	session := db.session
	search := func(query string) []int {
		return replayIssueIds(t, db, db.search(t, session, query, "&sticky=false"), session)
	}
	for _, probe := range []struct {
		name, query string
		ids         []int
	}{
		{"exact_case", "Quartz", []int{701, 702, 703}},
		{"case_mismatch", "quartz", []int{}},
		{"leading_percent", "%uartz", []int{701, 702, 703}},
		{"internal_percent", "Q%tz", []int{701, 702, 703}},
		{"percent_all", "%", []int{701, 702, 703, 707}},
		{"steps_only", "StepNeedle", []int{701}},
		{"additional_only", "AdditionalNeedle", []int{702}},
		{"search_by_note_number", "7901", []int{701}},
		{"decimal_note_number", "7901.9", []int{701}},
		{"scientific_note_number", "7.901e3", []int{701}},
		{"own_private_note_text", "OwnPrivateSapphire", []int{702}},
		{"own_private_note_number", "7904", []int{702}},
		{"foreign_private_note_text", "OtherPrivateEmerald", []int{}},
		{"foreign_private_note_number", "7905", []int{}},
		{"separate_note_terms_vs_same_row", "NoteAlpha NoteBeta", []int{702}},
		{"same_note_row_positive_and_negative", "NoteAlpha -NoteBeta", []int{701}},
		{"note_free_positive_control", "NoteFreeControl", []int{707}},
		{"note_free_negation", "NoteFreeControl -UniqueAbsentToken", []int{}},
		{"duplicate_last_negated", "NoteAlpha -NoteAlpha", []int{701, 702, 703}},
		{"duplicate_last_positive", "-NoteAlpha NoteAlpha", []int{701, 702}},
		{"unquoted_terms", "Quartz synchronizes", []int{701, 702}},
		{"quoted_phrase", `"synchronizes the workspace"`, []int{701}},
		{"single_quoted_phrase", "'synchronizes the workspace'", []int{701}},
		{"negated_word", "Quartz -private", []int{701, 702}},
		{"negated_phrase", `Quartz -"synchronizes the workspace"`, []int{702, 703}},
		{"numeric_issue_id", "702", []int{702}},
		{"public_note", "public lighthouse", []int{701}},
		{"other_users_private_note", "private vault", []int{}},
		{"wildcard_underscore", "Q_artz", []int{701, 702, 703}},
	} {
		expected[probe.name], actual[probe.name] = probe.ids, search(probe.query)
	}
	continuation, accepted, err := db.server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatalf("advanced replay session unavailable: %v", err)
	}
	session = continuation
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE actor_id=$1 AND project_id=$2", firstActor, pilotProject)
	expected["after_grant_text"], actual["after_grant_text"] = []int{703}, search("OtherPrivateEmerald")
	expected["after_grant_alias"], actual["after_grant_alias"] = []int{703}, search("7905")
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE actor_id=$1 AND project_id=$2", firstActor, pilotProject)
	expected["after_withdrawal_text"], actual["after_withdrawal_text"] = []int{}, search("OtherPrivateEmerald")
	expected["after_withdrawal_alias"], actual["after_withdrawal_alias"] = []int{}, search("7905")
	expected["working_preserved"], actual["working_preserved"] = true, reflect.DeepEqual(before, db.working(t))
	label := ""
	if broken {
		label = "note_free_negation"
	}
	assertReplay(t, expected, actual, label, []int{707})
}

// Supplemental replay 45c7af9a-3f99-43a9-bfd7-34b99cd03f2a and break b9b96c50-9850-4cd9-8817-8c59974591d8.
func TestLegacyAdvancedSyntaxReplay(t *testing.T)      { replayAdvancedSyntax(t, false) }
func TestLegacyAdvancedSyntaxReplayBreak(t *testing.T) { replayAdvancedSyntax(t, true) }

type replaySummaryCount struct{ Open, Resolved, Closed, Total int }

var replaySummaryPattern = regexp.MustCompile(`data-summary-(status|project)="([^"]+)" data-open="(\d+)" data-resolved="(\d+)" data-closed="(\d+)">(\d+)</dd>`)

func replaySummaryFrom(body string) map[string]replaySummaryCount {
	groups := make(map[string]replaySummaryCount)
	for _, values := range replaySummaryPattern.FindAllStringSubmatch(body, -1) {
		open, _ := strconv.Atoi(values[3])
		resolved, _ := strconv.Atoi(values[4])
		closed, _ := strconv.Atoi(values[5])
		total, _ := strconv.Atoi(values[6])
		groups[values[1]+":"+strings.ToLower(values[2])] = replaySummaryCount{open, resolved, closed, total}
	}
	return groups
}

func replaySummary(t *testing.T, broken bool) {
	t.Helper()
	db := openFilterDB(t)
	seedCoreSearch(t, db)
	db.exec(t, "UPDATE projects SET name='Test Project' WHERE id=$1", pilotProject)
	db.exec(t, "UPDATE issues SET status='closed' WHERE legacy_issue_id=702")
	db.exec(t, "UPDATE issues SET status='resolved' WHERE legacy_issue_id=703")
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	working := workspacePath + "?" + db.scope + "&view=working"
	actions := func(values url.Values) string {
		t.Helper()
		return db.submit(t, db.action(t, working, db.session, "fresh", values), db.session)
	}
	persist := actions(url.Values{"search": {"Quartz"}, "status[]": {"10"}, "destination": {"summary"}})
	beforeTemp := db.working(t)
	browse := replayIssueIds(t, db, working, db.session)
	temporary := actions(url.Values{"status[]": {"90"}, "destination": {"summary"}, "temporary": {"true"}})
	temporaryURL, _ := url.Parse(temporary)
	temporaryBrowse := workspacePath + "?" + temporaryURL.RawQuery
	temporaryIDs := replayIssueIds(t, db, temporaryBrowse, db.session)
	unkeyed := visit(db.server, http.MethodGet, persist, "", db.session, nil)
	keyed := visit(db.server, http.MethodGet, temporary, "", db.session, nil)
	unknown := visit(db.server, http.MethodGet,
		summaryPath+"?"+db.scope+"&view=temporary&filter="+strings.Repeat("A", 43), "", db.session, nil)
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	below := visit(db.server, http.MethodGet, temporary, "", db.session, nil)
	belowUnkeyed := visit(db.server, http.MethodGet, persist, "", db.session, nil)
	actual := replayValues{
		"working_before": beforeTemp.Search, "working_rows": browse, "temporary_rows": temporaryIDs,
		"persistent_destination": persist, "temporary_destination": temporaryURL.Path,
		"temporary_key":         signatureValue(temporaryURL.Query().Get("filter")),
		"persistent_aggregates": replaySummaryFrom(unkeyed.Body.String()),
		"temporary_aggregates":  replaySummaryFrom(keyed.Body.String()),
		"persistent_http":       unkeyed.Code, "temporary_http": keyed.Code,
		"target_unknown_key_http": unknown.Code, "target_unknown_key_body": unknown.Body.String(),
		"below_http": below.Code, "below_aggregates": replaySummaryFrom(below.Body.String()),
		"below_unkeyed_http": belowUnkeyed.Code, "below_unkeyed_aggregates": replaySummaryFrom(belowUnkeyed.Body.String()),
		"working_unchanged": reflect.DeepEqual(beforeTemp, db.working(t)),
	}
	expected := replayValues{
		"working_before": "Quartz", "working_rows": []int{701}, "temporary_rows": []int{702},
		"persistent_destination": summaryPath + "?" + db.scope, "temporary_destination": summaryPath,
		"temporary_key": true,
		"persistent_aggregates": map[string]replaySummaryCount{"status:new": {1, 0, 0, 1},
			"status:resolved": {0, 1, 0, 1}, "status:closed": {0, 0, 1, 1}, "project:test project": {1, 1, 1, 3}},
		"temporary_aggregates": map[string]replaySummaryCount{"status:closed": {0, 0, 1, 1}, "project:test project": {0, 0, 1, 1}},
		"persistent_http":      200, "temporary_http": 200, "target_unknown_key_http": 404,
		"target_unknown_key_body": "Filter unavailable.\n", "below_http": 403,
		"below_aggregates": map[string]replaySummaryCount{}, "below_unkeyed_http": 403,
		"below_unkeyed_aggregates": map[string]replaySummaryCount{}, "working_unchanged": true,
	}
	label := ""
	brokenCounts := map[string]replaySummaryCount{"status:closed": {0, 0, 2, 2}, "project:test project": {0, 0, 1, 1}}
	if broken {
		label = "temporary_aggregates"
	}
	assertReplay(t, expected, actual, label, brokenCounts)
}

// Summary replay 83ac6c4d-092c-4fbf-bf48-108bdc847911 and break 6aadb19c-c56d-468e-8e48-04f54c27f16d.
func TestLegacyFilterSummaryReplay(t *testing.T)      { replaySummary(t, false) }
func TestLegacyFilterSummaryReplayBreak(t *testing.T) { replaySummary(t, true) }
