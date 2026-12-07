package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

const supplementalLegacyRevision = "3c2f93d64fee9783154415b1aee99f733818601e"

type supplementalCheck struct {
	name string
	got  any
	want any
}

func compareSupplemental(checks []supplementalCheck) error {
	for _, check := range checks {
		if !reflect.DeepEqual(check.got, check.want) {
			return fmt.Errorf("%s: got %v, want %v", check.name, check.got, check.want)
		}
	}
	return nil
}

func verifySupplemental(t *testing.T, checks []supplementalCheck, breakName string, replacement any) {
	t.Helper()
	if err := compareSupplemental(checks); err != nil {
		t.Fatalf("untampered replay: %v", err)
	}
	if breakName == "" {
		return
	}
	for i := range checks {
		if checks[i].name == breakName {
			checks[i].want = replacement
		}
	}
	if err := compareSupplemental(checks); err == nil || !strings.HasPrefix(err.Error(), breakName+":") {
		t.Fatalf("changed expected %s did not fail its comparison: %v", breakName, err)
	}
}

func readSupplementalLegacy(t *testing.T, family string, out any) {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy-" + family + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var header struct {
		Revision string `json:"legacy_reference"`
	}
	if err := json.Unmarshal(raw, &header); err != nil || header.Revision != supplementalLegacyRevision {
		t.Fatalf("legacy %s capture is invalid or from another revision: %v", family, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
}

func supplementalRows(t *testing.T, db filterDB, location string) []int {
	t.Helper()
	page := visit(db.server, http.MethodGet, location, "", db.session, nil)
	if page.Code != 200 {
		t.Fatalf("workspace observation returned %d: %s", page.Code, page.Body.String())
	}
	rows := queueRowIDs(page.Body.String())
	ids := make([]int, len(rows))
	for i, row := range rows {
		ordinal, err := strconv.Atoi(strings.TrimPrefix(row, workspaceFixtureID(0)[:24]))
		if err != nil || workspaceFixtureID(ordinal) != row {
			t.Fatalf("unmapped workspace issue ID %q", row)
		}
		ids[i] = ordinal
	}
	return ids
}

func supplementalSearch(t *testing.T, db filterDB, scope string, values url.Values) string {
	t.Helper()
	db.scope = scope
	return db.search(t, db.session, "", "&"+values.Encode())
}

func supplementalWorkingURL(scope string) string {
	if scope == "" {
		return workspacePath + "?view=working"
	}
	return workspacePath + "?" + scope + "&view=working"
}

func supplementalWorkingChoice(t *testing.T, db filterDB, scope string, values url.Values) string {
	t.Helper()
	values.Set("sort", "id")
	values.Set("dir", "ASC")
	return db.submit(t, db.action(t, supplementalWorkingURL(scope), db.session, "fresh", values), db.session)
}

func supplementalWorkingBytes(t *testing.T, db filterDB, scope string) string {
	t.Helper()
	var raw string
	err := db.admin.QueryRow(context.Background(), `SELECT COALESCE((SELECT filter::text FROM workspace_working_filters
		WHERE actor_id=$1 AND scope=$2),'')`, firstActor, scope).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func supplementalScopeIDs(t *testing.T, db filterDB) {
	t.Helper()
	db.exec(t, `UPDATE projects SET legacy_project_id=702 WHERE id=$1;
		UPDATE projects SET legacy_project_id=703 WHERE id=$2`, publicProject, otherPrivate)
}

type legacyCategoryView struct {
	Rows                      []int    `json:"visible_issue_ids"`
	SuppliedCategorySelectors []string `json:"supplied_category_selectors"`
	StoredCategorySelectors   []string `json:"stored_category_selectors"`
	StoredProjectSelectors    []int64  `json:"stored_project_selectors"`
	Scope                     int      `json:"supplied_project_scope"`
	WorkingRowUnchanged       bool     `json:"working_row_unchanged"`
}

func collectLegacyCategoryReplay(t *testing.T) []supplementalCheck {
	t.Helper()
	var legacy struct {
		Working   map[string]legacyCategoryView `json:"persistent_actions"`
		Temporary map[string]legacyCategoryView `json:"temporary_searches"`
	}
	readSupplementalLegacy(t, "category", &legacy)
	db := openFilterDB(t)
	supplementalScopeIDs(t, db)
	const shared = "Shared fixture category"
	db.exec(t, `UPDATE project_categories SET name=$1 WHERE id IN ($2,$3);
		UPDATE project_categories SET name='Different fixture category' WHERE id=$4;
		INSERT INTO project_categories (id,project_id,name,enabled) VALUES ($5,$6,$1,true),($7,$8,'Removed fixture category',true)`,
		shared, pilotCategory, foreignCategory, secondCategory, workspaceFixtureID(94113), otherPrivate,
		workspaceFixtureID(94114), pilotProject)
	for id := 701; id <= 706; id++ {
		actor, visibility := firstActor, "public"
		if id == 703 {
			visibility = "private"
		}
		if id == 704 {
			actor, visibility = secondActor, "private"
		}
		db.issue(t, id, actor, fmt.Sprintf("Category case %d", id), "", "", "", "new", visibility)
	}
	for _, issue := range []struct {
		id       int
		project  string
		category string
	}{
		{702, pilotProject, secondCategory},
		{703, pilotProject, workspaceFixtureID(94114)},
		{705, publicProject, foreignCategory},
		{706, otherPrivate, workspaceFixtureID(94113)},
	} {
		db.exec(t, "UPDATE issues SET project_id=$1,category_id=$2 WHERE id=$3",
			issue.project, issue.category, workspaceFixtureID(issue.id))
	}
	// The legacy removal maps to a missing owning-project category label; the target retains historical UUIDs.
	db.exec(t, "DELETE FROM project_categories WHERE id=$1", workspaceFixtureID(94114))

	var checks []supplementalCheck
	for _, name := range []string{"shared_name", "name_or_none", "none_after_category_removal"} {
		value := legacy.Working[name]
		redirect := supplementalWorkingChoice(t, db, "", url.Values{
			"category_id[]": value.StoredCategorySelectors, "project_id[]": {"0"},
		})
		checks = append(checks, supplementalCheck{"working/" + name, supplementalRows(t, db, redirect), value.Rows})
		filter, err := db.store.Working(context.Background(), firstActor, "", db.config.Defaults(false))
		if err != nil {
			t.Fatal(err)
		}
		checks = append(checks,
			supplementalCheck{"working/selectors/" + name, filter.Strings["category_id"], value.StoredCategorySelectors},
			supplementalCheck{"working/projects/" + name, filter.Numbers["project_id"], value.StoredProjectSelectors})
	}
	before := supplementalWorkingBytes(t, db, "")
	projectBefore := supplementalWorkingBytes(t, db, pilotProject)
	for _, name := range []string{"shared_name", "first_project_only", "different_name", "category_id_as_text", "name_or_none", "none_after_category_removal"} {
		ref := legacy.Temporary[name]
		scope := ""
		if ref.Scope == 1 {
			scope = db.scope
		}
		redirect := supplementalSearch(t, db, scope, url.Values{
			"category_id[]": ref.SuppliedCategorySelectors, "project_id[]": {strconv.Itoa(ref.Scope)},
		})
		checks = append(checks, supplementalCheck{"temporary/" + name, supplementalRows(t, db, redirect), ref.Rows},
			supplementalCheck{"temporary/working_unchanged/" + name, supplementalWorkingBytes(t, db, "") == before &&
				supplementalWorkingBytes(t, db, pilotProject) == projectBefore, ref.WorkingRowUnchanged})
	}
	return checks
}

// SR-128-0 / SR-129-0 category capture d08ac25c-5d72-448a-91ce-fa5fb875cae0. TestCase ccf0a6b7-a36c-4395-bdf0-9b52fbd7eaa3.
func TestLegacyCategoryReplay(t *testing.T) {
	verifySupplemental(t, collectLegacyCategoryReplay(t), "", nil)
}

// SR-128-0 / SR-129-0 category comparator break. TestCase 5189aa97-e686-4100-b51f-a947bd1833f1.
func TestLegacyCategoryBreak(t *testing.T) {
	verifySupplemental(t, collectLegacyCategoryReplay(t), "temporary/shared_name", []int{701, 705, 706})
}

func collectLegacyDateReplay(t *testing.T) []supplementalCheck {
	t.Helper()
	var legacy struct {
		Observations []struct {
			Name   string         `json:"case"`
			Mode   string         `json:"mode"`
			Fields map[string]any `json:"fields"`
			Rows   []int          `json:"visible_issue_ids"`
		} `json:"browser_observations"`
		Working          map[string]map[string]any `json:"normalized_working_fields"`
		WorkingUnchanged bool                      `json:"temporary_searches_left_working_row_unchanged"`
	}
	readSupplementalLegacy(t, "date-filter", &legacy)
	db := openFilterDB(t)
	supplementalScopeIDs(t, db)
	dateCategory := workspaceFixtureID(94171)
	db.exec(t, `INSERT INTO project_categories (id,project_id,name,enabled) VALUES ($1,$2,'Date probe category',true)`, dateCategory, pilotProject)
	for _, issue := range []struct {
		id      int
		actor   string
		project string
		cat     string
		status  string
		private bool
		submit  string
		update  string
	}{
		{701, firstActor, pilotProject, pilotCategory, "new", false, "15T00:00:00", "16T00:00:00"},
		{702, firstActor, pilotProject, dateCategory, "in-progress", false, "15T23:59:59", "16T01:00:00"},
		{703, firstActor, pilotProject, pilotCategory, "in-progress", true, "14T23:59:59", "15T00:00:00"},
		{704, secondActor, pilotProject, pilotCategory, "new", true, "15T12:00:00", "15T12:00:00"},
		{705, firstActor, publicProject, foreignCategory, "new", false, "15T12:00:00", "15T12:00:00"},
		{706, firstActor, otherPrivate, pilotCategory, "new", false, "15T12:00:00", "15T12:00:00"},
		{707, firstActor, pilotProject, pilotCategory, "resolved", false, "15T08:00:00", "15T12:00:00"},
		{708, firstActor, pilotProject, pilotCategory, "in-progress", false, "14T00:00:00", "15T23:59:59"},
		{709, firstActor, pilotProject, pilotCategory, "new", false, "14T00:00:00", "14T23:59:59"},
		{710, firstActor, pilotProject, pilotCategory, "new", false, "16T00:00:00", "16T00:00:00"},
		{711, firstActor, pilotProject, dateCategory, "new", false, "15T00:00:00", "15T23:59:59"},
	} {
		visibility := "public"
		if issue.private {
			visibility = "private"
		}
		db.issue(t, issue.id, issue.actor, fmt.Sprintf("Date case %d", issue.id), "", "", "", issue.status, visibility)
		db.exec(t, `UPDATE issues SET project_id=$1,category_id=$2,created_at=$3,updated_at=$4 WHERE id=$5`,
			issue.project, issue.cat, "2025-01-"+issue.submit+"Z", "2025-01-"+issue.update+"Z", workspaceFixtureID(issue.id))
	}

	var checks []supplementalCheck
	var before string
	allBefore := supplementalWorkingBytes(t, db, "")
	for _, observed := range legacy.Observations {
		t.Logf("legacy date case: %s", observed.Name)
		values := make(url.Values)
		for field, val := range observed.Fields {
			values.Set(field, fmt.Sprint(val))
		}
		if observed.Mode == "temporary search" {
			scope := db.scope
			if values.Get("project_id") == "0" {
				scope = ""
			}
			redirect := supplementalSearch(t, db, scope, values)
			checks = append(checks, supplementalCheck{observed.Name, supplementalRows(t, db, redirect), observed.Rows})
			checks = append(checks, supplementalCheck{observed.Name + "/working_unchanged",
				supplementalWorkingBytes(t, db, pilotProject) == before &&
					supplementalWorkingBytes(t, db, "") == allBefore, legacy.WorkingUnchanged})
		} else {
			redirect := supplementalWorkingChoice(t, db, db.scope, values)
			checks = append(checks, supplementalCheck{observed.Name, supplementalRows(t, db, redirect), observed.Rows})
			add := normalizedDateFields(db.working(t))
			for field, value := range legacy.Working[observed.Name] {
				checks = append(checks, supplementalCheck{observed.Name + "/" + field, jsonScalar(t, add[field]), jsonScalar(t, value)})
			}
			if observed.Name == "initial working defaults" {
				before = supplementalWorkingBytes(t, db, pilotProject)
				if before == "" {
					t.Fatal("baseline was never persisted")
				}
			}
		}
	}
	return checks
}

func jsonScalar(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func normalizedDateFields(filter reporting.CompatibilityFilter) map[string]any {
	return map[string]any{
		"filter_by_date": filter.Submitted.Enabled, "filter_by_last_updated_date": filter.Updated.Enabled,
		"match_type": filter.MatchType, "project_id": filter.Numbers["project_id"],
		"status": filter.Numbers["status"], "category_id": filter.Strings["category_id"],
		"start_day": filter.Submitted.StartDay, "start_month": filter.Submitted.StartMonth, "start_year": filter.Submitted.StartYear,
		"end_day": filter.Submitted.EndDay, "end_month": filter.Submitted.EndMonth, "end_year": filter.Submitted.EndYear,
		"last_updated_start_day": filter.Updated.StartDay, "last_updated_start_month": filter.Updated.StartMonth,
		"last_updated_start_year": filter.Updated.StartYear, "last_updated_end_day": filter.Updated.EndDay,
		"last_updated_end_month": filter.Updated.EndMonth, "last_updated_end_year": filter.Updated.EndYear,
	}
}

// SR-128-0 / SR-129-0 date capture da93837d-6503-49c9-87ab-03b5b236c217. TestCase 25452018-c5a8-4c29-9be3-f335d5e08459.
func TestLegacyDateFiltersReplay(t *testing.T) {
	verifySupplemental(t, collectLegacyDateReplay(t), "", nil)
}

// SR-128-0 / SR-129-0 date comparator break. TestCase d0f76be9-cc7b-489e-a5d2-cf0a1a02aae2.
func TestLegacyDateFiltersBreak(t *testing.T) {
	verifySupplemental(t, collectLegacyDateReplay(t), "temporary last updated single day", []int{701, 703, 707, 708, 711})
}

func seedLegacyGeneralize(t *testing.T, db filterDB) {
	t.Helper()
	supplementalScopeIDs(t, db)
	db.exec(t, "UPDATE project_categories SET name='Web application' WHERE id=$1", pilotCategory)
	for _, issue := range []struct {
		id      int
		actor   string
		summary string
		status  string
		view    string
	}{
		{701, firstActor, "Quartz synchronizes the workspace", "new", "public"},
		{702, firstActor, "Granite changes the workspace", "in-progress", "public"},
		{703, firstActor, "Quartz private reporter issue", "new", "private"},
		{704, secondActor, "Quartz hidden reporter issue", "new", "private"},
		{705, firstActor, "Quartz outside selected project", "new", "public"},
		{706, firstActor, "Quartz unavailable project", "new", "public"},
	} {
		db.issue(t, issue.id, issue.actor, issue.summary, "", "", "", issue.status, issue.view)
	}
	db.exec(t, `UPDATE issues SET project_id=$1,category_id=$2 WHERE id=$3;
		UPDATE issues SET project_id=$4 WHERE id=$5;
		UPDATE issues SET platform='Fixture platform',os='Fixture OS',os_build='Fixture kernel'
			WHERE legacy_issue_id IN (701,703,704,705,706);
		UPDATE issues SET assignee_id=$6,build='Fixture build',version='Fixture version',
			fixed_in_version='Fixture fixed',target_version='Fixture target',priority=40 WHERE id=$7;
		INSERT INTO legacy_actor_aliases (legacy_actor_id,actor_id) VALUES (3,$6);
		INSERT INTO issue_monitors (issue_id,actor_id) VALUES ($7,$6);
		INSERT INTO issue_notes (issue_id,legacy_note_id,author_id,note,visibility)
			VALUES ($7,94101,$6,'Generalize filter fixture note','public');
		INSERT INTO issue_relationships (source_issue_id,target_issue_id,relationship_type) VALUES ($7,$8,1);
		INSERT INTO issue_custom_filter_fields (project_id,legacy_field_id,kind,read_threshold) VALUES
			($9,94101,'text',10),($9,94102,'text',10),($9,94103,'date',10);
		INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,value,epoch_date) VALUES
			($7,94101,'Blue',NULL),($7,94102,'Alpha',NULL),($7,94103,NULL,1735689600),
			($10,94101,'Green',NULL),($10,94102,'Beta',NULL),($10,94103,NULL,1735862400)`,
		publicProject, foreignCategory, workspaceFixtureID(705), otherPrivate, workspaceFixtureID(706),
		firstActor, workspaceFixtureID(701), workspaceFixtureID(702), pilotProject, workspaceFixtureID(703))
}

type legacyGeneralizeView struct {
	Rows   []int          `json:"visible_issue_ids"`
	Fields map[string]any `json:"reset_fields"`
}

func setLegacyGeneralizeFields(values url.Values, fields map[string]any) {
	for name, value := range fields {
		switch v := value.(type) {
		case []any:
			for _, item := range v {
				formName := name + "[]"
				if len(v) == 1 {
					formName = name
				}
				values.Add(formName, fmt.Sprint(item))
			}
		case map[string]any:
			for key, val := range v {
				for _, item := range val.([]any) {
					values.Add("custom_field_"+key, fmt.Sprint(item))
				}
			}
		default:
			values.Set(name, fmt.Sprint(value))
		}
	}
}

func generalizeFields(filter reporting.CompatibilityFilter) map[string]any {
	got := make(map[string]any)
	for name, values := range filter.Numbers {
		got[name] = values
	}
	for name, values := range filter.Strings {
		got[name] = values
	}
	custom := make(map[string][]string)
	for _, key := range []string{"94101", "94102"} {
		value := filter.Custom[key].Choices
		if len(value) == 0 {
			value = []string{"0"}
		}
		custom[key] = value
	}
	var columns, directions []string
	for _, term := range filter.Sort {
		columns = append(columns, term.Column)
		direction := "DESC"
		if term.Ascending {
			direction = "ASC"
		}
		directions = append(directions, direction)
	}
	got["custom_fields"] = custom
	got["relationship_bug"], got["relationship_type"] = filter.RelatedIssue, filter.Relationship
	got["search"], got["per_page"] = filter.Search, filter.PageSize
	got["sort"], got["dir"] = strings.Join(columns, ","), strings.Join(directions, ",")
	return got
}

func withoutGeneralizeResets(filter reporting.CompatibilityFilter, resets map[string]any) reporting.CompatibilityFilter {
	out := filter.Clone()
	for name := range resets {
		delete(out.Numbers, name)
		delete(out.Strings, name)
	}
	out.Custom = nil
	out.RelatedIssue, out.Relationship = 0, 0
	return out
}

func collectLegacyGeneralizeReplay(t *testing.T) []supplementalCheck {
	t.Helper()
	var legacy struct {
		Before   legacyGeneralizeView `json:"before"`
		After    legacyGeneralizeView `json:"after"`
		Retained map[string]any       `json:"retained_fields"`
		Stable   bool                 `json:"all_other_stored_fields_unchanged"`
	}
	readSupplementalLegacy(t, "generalize", &legacy)
	db := openFilterDB(t)
	seedLegacyGeneralize(t, db)
	values := make(url.Values)
	setLegacyGeneralizeFields(values, legacy.Before.Fields)
	setLegacyGeneralizeFields(values, legacy.Retained)
	working := supplementalWorkingURL(db.scope)
	beforeURL := db.submit(t, db.action(t, working, db.session, "fresh", values), db.session)
	beforeRows, beforeState := supplementalRows(t, db, beforeURL), db.working(t)
	afterURL := db.submit(t, db.action(t, beforeURL, db.session, "generalize", url.Values{}), db.session)
	afterRows, afterState := supplementalRows(t, db, afterURL), db.working(t)
	checks := []supplementalCheck{
		{"before/rows", beforeRows, legacy.Before.Rows}, {"after/rows", afterRows, legacy.After.Rows},
		{"before/url_remains_immutable", supplementalRows(t, db, beforeURL), legacy.Before.Rows},
		{"working/rows", supplementalRows(t, db, working), legacy.After.Rows},
		{"all_other_stored_fields_unchanged", reflect.DeepEqual(
			withoutGeneralizeResets(beforeState, legacy.Before.Fields),
			withoutGeneralizeResets(afterState, legacy.After.Fields)), legacy.Stable},
	}

	for _, phase := range []struct {
		name      string
		observed  reporting.CompatibilityFilter
		resetRefs map[string]any
	}{
		{"before", beforeState, legacy.Before.Fields},
		{"after", afterState, legacy.After.Fields},
	} {
		projection := generalizeFields(phase.observed)
		for name, want := range phase.resetRefs {
			checks = append(checks, supplementalCheck{phase.name + "/reset/" + name, jsonScalar(t, projection[name]), jsonScalar(t, want)})
		}
		for name, want := range legacy.Retained {
			checks = append(checks, supplementalCheck{phase.name + "/retained/" + name, jsonScalar(t, projection[name]), jsonScalar(t, want)})
		}
	}
	for name, field := range afterState.Custom {
		checks = append(checks, supplementalCheck{"after/custom_type_and_default/" + name, field, reporting.CustomValue{Type: beforeState.Custom[name].Type}})
	}
	return checks
}

// SR-129-0 persistent Generalize capture 3a1977e0-3c76-4226-96d4-b5c5a758ab87. TestCase e988b069-5a87-4778-abe4-1369ac26ca5d.
func TestLegacyPersistentGeneralizeReplay(t *testing.T) {
	verifySupplemental(t, collectLegacyGeneralizeReplay(t), "", nil)
}

// SR-129-0 persistent Generalize comparator break. TestCase abd941f3-b9a8-44d3-ab9d-d1b6c44729af.
func TestLegacyPersistentGeneralizeBreak(t *testing.T) {
	verifySupplemental(t, collectLegacyGeneralizeReplay(t), "after/retained/severity", "[70]")
}

type legacyGeneralizeDate struct {
	Operator int64 `json:"control"`
	Start    int64 `json:"start_timestamp"`
	End      int64 `json:"end_timestamp"`
}

type legacyTemporaryGeneralizeView struct {
	Rows []int                `json:"visible_issue_ids"`
	Date legacyGeneralizeDate `json:"date"`
}

func tempGeneralizeView(t *testing.T, db filterDB, location string) legacyTemporaryGeneralizeView {
	t.Helper()
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	key := parsed.Query().Get("filter")
	filter := reporting.CompatibilityFilter{}
	if key == "" {
		filter = db.working(t)
	} else {
		snapshot, err := db.server.compatibilityFilters.state.Resolve(db.session, firstActor, pilotProject, key)
		if err != nil || snapshot.Persistent {
			t.Fatalf("authorized temporary snapshot unavailable or had wrong storage mode: %v", err)
		}
		filter = snapshot.Filter
	}
	date, ok := filter.Custom["94103"]
	if !ok || date.Type != reporting.CustomDate {
		t.Fatal("configured custom date field unavailable")
	}
	return legacyTemporaryGeneralizeView{
		Rows: supplementalRows(t, db, location),
		Date: legacyGeneralizeDate{Operator: date.DateOperator, Start: date.FirstTimestamp, End: date.LastTimestamp},
	}
}

func collectLegacyTemporaryGeneralizeReplay(t *testing.T) []supplementalCheck {
	t.Helper()
	var legacy struct {
		Working   legacyTemporaryGeneralizeView `json:"working"`
		Temporary legacyTemporaryGeneralizeView `json:"temporary_date_filter"`
		Reuse     struct {
			SameKey bool                          `json:"same_key"`
			Updated legacyTemporaryGeneralizeView `json:"original_url_now"`
		} `json:"generalize_reusing_key"`
		Fork struct {
			DifferentKey bool                          `json:"different_key"`
			Original     legacyTemporaryGeneralizeView `json:"original_url_still"`
			Updated      legacyTemporaryGeneralizeView `json:"new_url"`
		} `json:"generalize_with_new_key"`
		BytesUnchanged bool `json:"working_filter_bytes_unchanged"`
	}
	readSupplementalLegacy(t, "temp-generalize", &legacy)
	db := openFilterDB(t)
	seedLegacyGeneralize(t, db)
	working := supplementalWorkingURL(db.scope)
	values := func() url.Values {
		return url.Values{
			"search": {"Quartz"}, "status": {"10"}, "hide_status": {"-2"}, "severity": {"50"},
			"resolution": {"10"}, "sort": {"id"}, "dir": {"ASC"}, "project_id": {"1"},
		}
	}
	persistent := values()
	persistent.Set("custom_field_94101", "Green")
	supplementalWorkingChoice(t, db, db.scope, persistent)
	before := supplementalWorkingBytes(t, db, pilotProject)
	if before == "" {
		t.Fatal("working filter was never persisted")
	}
	initialWorking := tempGeneralizeView(t, db, working)
	fresh := func() string {
		fields := values()
		fields.Set("temporary", "1")
		fields.Set("custom_field_94103_control", strconv.FormatInt(legacy.Temporary.Date.Operator, 10))
		fields.Set("custom_field_94103_start_timestamp", strconv.FormatInt(legacy.Temporary.Date.Start, 10))
		fields.Set("custom_field_94103_end_timestamp", strconv.FormatInt(legacy.Temporary.Date.End, 10))
		return db.submit(t, db.action(t, working, db.session, "fresh", fields), db.session)
	}
	reuseSource := fresh()
	narrowed := tempGeneralizeView(t, db, reuseSource)
	reused := db.submit(t, db.action(t, reuseSource, db.session, "generalize", url.Values{}), db.session)
	broadened := tempGeneralizeView(t, db, reuseSource)
	forkSource := fresh()
	original := tempGeneralizeView(t, db, forkSource)
	forked := db.submit(t, db.action(t, forkSource, db.session, "generalize", url.Values{"new": {"1"}}), db.session)
	return []supplementalCheck{
		{"working/before", initialWorking, legacy.Working},
		{"temporary/narrowed", narrowed, legacy.Temporary},
		{"reuse/same_key", reused == reuseSource, legacy.Reuse.SameKey},
		{"reuse/original_url_now", broadened, legacy.Reuse.Updated},
		{"fork/before", original, legacy.Temporary},
		{"fork/different_key", forkSource != reuseSource && forked != reuseSource && forked != forkSource, legacy.Fork.DifferentKey},
		{"fork/original_url_still", tempGeneralizeView(t, db, forkSource), legacy.Fork.Original},
		{"fork/new_url", tempGeneralizeView(t, db, forked), legacy.Fork.Updated},
		{"reuse/untouched_by_fork", tempGeneralizeView(t, db, reuseSource), legacy.Reuse.Updated},
		{"working/bytes_unchanged", supplementalWorkingBytes(t, db, pilotProject) == before, legacy.BytesUnchanged},
		{"working/after", tempGeneralizeView(t, db, working), legacy.Working},
	}
}

// SR-129-0 temporary Generalize capture 6e4cb781-3e77-4cea-b3f3-d8b96030b13a. TestCase 7eac526b-e648-48fe-97a0-c6cd40d1cf9f.
func TestLegacyTemporaryGeneralizeReplay(t *testing.T) {
	verifySupplemental(t, collectLegacyTemporaryGeneralizeReplay(t), "", nil)
}

// SR-129-0 temporary Generalize comparator break. TestCase 88441921-a63f-4e43-b0cf-2745bda29495.
func TestLegacyTemporaryGeneralizeBreak(t *testing.T) {
	checks := collectLegacyTemporaryGeneralizeReplay(t)
	const oldKey = "fork/original_url_still"
	for _, check := range checks {
		if check.name == oldKey {
			mutated := check.want.(legacyTemporaryGeneralizeView)
			mutated.Rows = []int{701, 703}
			verifySupplemental(t, checks, oldKey, mutated)
			return
		}
	}
	t.Fatal("old-key observation missing")
}
