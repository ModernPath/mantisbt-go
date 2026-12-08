package api_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

func names(filters []listedFilter) []string {
	out := make([]string, len(filters))
	for i, filter := range filters {
		out[i] = filter.Name
	}
	return out
}

// TestCase dcb7f7a0-ec88-45c3-a275-cb9aad3f7c7e
func TestNativeFilterDiscoveryFlow(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, []string{"issue-read"}, nil)
	x.seedFilter(t, ownerID, p1, "Owner private", false, x.defaults())
	x.seedFilter(t, otherID, p1, "Other public", true, x.defaults())
	x.seedFilter(t, otherID, p1, "Other private", false, x.defaults())
	x.seedFilter(t, otherID, "", "Global public", true, x.defaults())
	send := x.httpsClient(t)
	// UR-322 c:f26cf822 the owner's integration lists P's filters: own private, the public and the global public, not the other's private.
	r := send(http.MethodGet, "/api/v1/projects/"+p1+"/filters", value, "", nil)
	var body struct {
		Items []listedFilter `json:"items"`
	}
	if r.status != http.StatusOK || json.Unmarshal(r.body, &body) != nil {
		t.Fatalf("list %d %q", r.status, r.body)
	}
	if got := names(body.Items); !slices.Equal(got, []string{"Global public", "Other public", "Owner private"}) {
		t.Fatalf("listed %v", got)
	}
}

// TestCase ed39754b-e66e-4844-9b89-3060828449f1
func TestNativeFilterList(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1, p2}, []string{"issue-read"}, nil)
	reportOnly, _ := x.seed(t, ownerID, "report only", []string{p1}, []string{"issue-report"}, nil)
	ownB := x.seedFilter(t, ownerID, p1, "Bravo", false, x.defaults())
	sameName1 := x.seedFilter(t, otherID, p1, "Alpha", true, x.defaults())
	sameName2 := x.seedFilter(t, otherID, "", "Alpha", true, x.defaults())
	x.seedFilter(t, otherID, p1, "Charlie hidden", false, x.defaults())
	x.seedFilter(t, ownerID, p2, "Delta of P2", false, x.defaults())
	w, items := x.listFilters(t, value, p1)
	expectStatus(t, w, http.StatusOK, "list")
	// SR-390 c:a58b8203 items of {"id","name","public","owner":{"id","username"}}.
	if keys := jsonKeys(t, w.Body.Bytes()); !slices.Equal(keys, []string{"items"}) {
		t.Fatalf("list keys %v; want items", keys)
	}
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	for _, item := range raw.Items {
		if keys := slices.Sorted(maps.Keys(item)); !slices.Equal(keys, []string{"id", "name", "owner", "public"}) {
			t.Fatalf("item keys %v", keys)
		}
		if keys := jsonKeys(t, item["owner"]); !slices.Equal(keys, []string{"id", "username"}) {
			t.Fatalf("owner keys %v", keys)
		}
	}
	// SR-390 c:a58b8203 project and global scope, owned or public, ordered by name then id.
	alpha := []string{sameName1, sameName2}
	slices.Sort(alpha)
	want := []string{alpha[0], alpha[1], ownB}
	got := make([]string, len(items))
	for i, item := range items {
		got[i] = item.ID
	}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v %v; want %v", names(items), got, want)
	}
	if items[2].Name != "Bravo" || items[2].Public || items[2].Owner.ID != ownerID || items[2].Owner.Username != "owner" ||
		!items[0].Public || items[0].Owner.ID != otherID || items[0].Owner.Username != "other" {
		t.Fatalf("listed filters %+v", items)
	}
	// SR-390 c:a58b8203 the list needs issue-read on the project.
	refused := x.bearer(http.MethodGet, "/api/v1/projects/"+p1+"/filters", reportOnly, "")
	expectEnvelope(t, refused, http.StatusForbidden, "insufficient_scope", nil, "without issue-read")
	// SR-390 c:a58b8203 both scopes are gated by the actor's role in the project; below the threshold the list has no items.
	x.exec(t, "INSERT INTO "+x.schema+".workspace_filter_policies (scope, named_threshold) VALUES ('"+p1+"', 70)")
	w, items = x.listFilters(t, value, p1)
	if w.Code != http.StatusOK || len(items) != 0 || !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("below threshold %d %q; want no items", w.Code, w.Body.String())
	}
	x.exec(t, "UPDATE "+x.schema+".project_members SET role_level=70 WHERE project_id='"+p1+"' AND actor_id='"+ownerID+"'")
	if _, items = x.listFilters(t, value, p1); len(items) != 3 {
		t.Fatalf("at the threshold %v; want 3", names(items))
	}
}

// TestCase 47f989b6-7848-4000-b936-1d8f10a2b0e8
func TestNativeFilterListRefusals(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1, p3}, []string{"issue-read"}, nil)
	x.seedFilter(t, otherID, p3, "Secret p3 filter", true, x.defaults())
	x.seedFilter(t, ownerID, p2, "Secret p2 filter", false, x.defaults())
	x.seedFilter(t, ownerID, p1, "Visible p1 filter", false, x.defaults())
	// Positive control: P's filters with a token covering P.
	w, items := x.listFilters(t, value, p1)
	if w.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("positive control %d %q", w.Code, w.Body.String())
	}
	// SR-390 c:544ad069 a project the owner cannot see: 404 not_found.
	notFound := x.bearer(http.MethodGet, "/api/v1/projects/"+p3+"/filters", value, "")
	expectEnvelope(t, notFound, http.StatusNotFound, "not_found", nil, "invisible project")
	missing := x.bearer(http.MethodGet, "/api/v1/projects/f0000000-0000-4000-8000-00000000000f/filters", value, "")
	expectEnvelope(t, missing, http.StatusNotFound, "not_found", nil, "missing project")
	// SR-390 c:544ad069 a visible project outside the token's scope: 403 insufficient_scope.
	scope := x.bearer(http.MethodGet, "/api/v1/projects/"+p2+"/filters", value, "")
	expectEnvelope(t, scope, http.StatusForbidden, "insufficient_scope", nil, "project outside scope")
	expectInsufficientScope(t, scope, "project outside scope")
	// SR-390 c:544ad069 neither body holds a filter name.
	for _, w := range []string{notFound.Body.String(), scope.Body.String(), missing.Body.String()} {
		if strings.Contains(w, "Secret") || strings.Contains(w, "filter\"") {
			t.Fatalf("refusal body holds a filter name: %q", w)
		}
	}
}

// TestCase 5c8f3295-840f-4388-890e-ca89a544f97e
func TestNativeFilterSearchFlow(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, []string{"issue-read"}, nil)
	a := x.seedIssue(t, p1, catP1, ownerID, "First", "public")
	b := x.seedIssue(t, p1, catP1, otherID, "Second", "public")
	x.seedIssue(t, p1, catP1, otherID, "Private to other", "private")
	filter := x.seedFilter(t, otherID, p1, "All of P", true, x.defaults())
	send := x.httpsClient(t)
	readable := []string{a, b}
	slices.Sort(readable)
	// UR-324 c:3c9e8b9d per_page=1 following links.next: the 2 readable issues in ascending ID, one per page.
	var seen []string
	next := filterIssuesPath(p1, filter, "per_page=1")
	for next != "" {
		r := send(http.MethodGet, next, value, "", nil)
		var page filterPage
		if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil || len(page.Items) != 1 {
			t.Fatalf("page %s: %d %q", next, r.status, r.body)
		}
		seen = append(seen, page.Items[0].ID)
		next = page.Links["next"]
		if len(seen) > 3 {
			t.Fatal("links.next does not end")
		}
	}
	if !slices.Equal(seen, readable) {
		t.Fatalf("paged %v; want %v", seen, readable)
	}
	// UR-324 c:3c9e8b9d the page after the last is 200 with empty items and no next.
	r := send(http.MethodGet, filterIssuesPath(p1, filter, "per_page=1&page=3"), value, "", nil)
	var page filterPage
	if r.status != http.StatusOK || json.Unmarshal(r.body, &page) != nil || len(page.Items) != 0 || page.Links["next"] != "" ||
		!strings.Contains(string(r.body), `"items":[]`) {
		t.Fatalf("page after the last %d %q", r.status, r.body)
	}
}

// TestCase de36e949-d1e7-4ef9-a51e-a9e3ee92083c
func TestNativeFilterSearchOrderAndAccess(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, []string{"issue-read"}, nil)
	var readable []string
	for _, summary := range []string{"Zulu", "Alpha", "Mike", "Echo"} {
		readable = append(readable, x.seedIssue(t, p1, catP1, ownerID, summary, "public"))
	}
	hidden := x.seedIssue(t, p1, catP1, otherID, "Hidden", "private")
	otherProject := x.seedIssue(t, p2, catP2, ownerID, "In P2", "public")
	x.exec(t, "UPDATE "+x.schema+".issues SET sticky=true WHERE id='"+readable[3]+"'")
	slices.Sort(readable)
	sorted := x.defaults()
	sorted.Sort = []reporting.SortTerm{{Column: "summary", Ascending: false}}
	sorted.Sticky = true
	filter := x.seedFilter(t, ownerID, p1, "Summary descending, sticky", false, sorted)
	w, page := x.searchPage(t, value, p1, filter, "")
	expectStatus(t, w, http.StatusOK, "search")
	// SR-394 c:f1ea1e39 ascending ID regardless of sort and sticky; only issues the actor can read now, of the project.
	if got := page.ids(); !slices.Equal(got, readable) {
		t.Fatalf("search %v; want %v (hidden %s, other project %s)", got, readable, hidden, otherProject)
	}
	// SR-394 c:f1ea1e39 each item is {"id","summary","status","project":{"id","name"}}.
	var raw struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &raw)
	for _, item := range raw.Items {
		if keys := slices.Sorted(maps.Keys(item)); !slices.Equal(keys, []string{"id", "project", "status", "summary"}) {
			t.Fatalf("item keys %v", keys)
		}
		if keys := jsonKeys(t, item["project"]); !slices.Equal(keys, []string{"id", "name"}) {
			t.Fatalf("item project keys %v", keys)
		}
	}
	if item := page.Items[0]; item.Status != "new" || item.Project.ID != p1 || item.Project.Name != "Alpha" || item.Summary == "" {
		t.Fatalf("item %+v", item)
	}
	// SR-394 c:f1ea1e39 readable now: an issue that becomes readable appears, one that stops being readable leaves.
	x.exec(t, "UPDATE "+x.schema+".issues SET visibility='public' WHERE id='"+hidden+"'")
	if _, page = x.searchPage(t, value, p1, filter, ""); len(page.Items) != 5 || !slices.Contains(page.ids(), hidden) {
		t.Fatalf("after the issue became readable: %v", page.ids())
	}
	x.exec(t, "UPDATE "+x.schema+".issues SET visibility='private', reporter_id='"+otherID+"' WHERE id='"+readable[0]+"'")
	w, page = x.searchPage(t, value, p1, filter, "")
	expectStatus(t, w, http.StatusOK, "after access change")
	if len(page.Items) != 4 || slices.Contains(page.ids(), readable[0]) {
		t.Fatalf("an issue the actor can no longer read is listed: %v", page.ids())
	}
}

// TestCase ca78d7e2-f712-4263-8a92-0c9fc6bbb621
func TestNativeFilterSearchSnapshotPaging(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, []string{"issue-read"}, nil)
	existing := []string{x.seedIssue(t, p1, catP1, ownerID, "One", "public"), x.seedIssue(t, p1, catP1, ownerID, "Two", "public")}
	slices.Sort(existing)
	filter := x.seedFilter(t, ownerID, p1, "All", false, x.defaults())
	var inserted []string
	x.search.AfterFilterRead = func(context.Context) {
		// Another connection commits a matching issue (one sorting first and one last) during the request.
		inserted = append(inserted,
			x.seedIssue(t, p1, catP1, ownerID, "Committed during the request", "public"))
		x.exec(t, "INSERT INTO "+x.schema+".issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES ('00000000-0000-4000-8000-000000000001', '"+p1+"', '"+catP1+"', '"+ownerID+"', 'Sorts first', 'd', '', '', 'new', 'open', 'public'), ('ffffffff-ffff-4fff-8fff-ffffffffffff', '"+p1+"', '"+catP1+"', '"+ownerID+"', 'Sorts last', 'd', '', '', 'new', 'open', 'public')")
	}
	// SR-394 c:b2242588 the page rows and next are read in one snapshot: an issue committed during the request appears in neither.
	w, page := x.searchPage(t, value, p1, filter, "per_page=2")
	x.search.AfterFilterRead = nil
	expectStatus(t, w, http.StatusOK, "search during commit")
	if len(inserted) != 1 {
		t.Fatal("the commit hook did not run")
	}
	if got := page.ids(); !slices.Equal(got, existing) {
		t.Fatalf("page %v; want the snapshot's %v", got, existing)
	}
	if _, present := page.Links["next"]; present {
		t.Fatalf("next %q points at issues committed after the snapshot", page.Links["next"])
	}
	// After the request the committed issues are there.
	if _, page = x.searchPage(t, value, p1, filter, "per_page=2"); page.Links["next"] == "" {
		t.Fatalf("later request %v has no next", page.ids())
	}
	// SR-394 c:b2242588 a page past the end returns 200 with empty items.
	w, page = x.searchPage(t, value, p1, filter, "page=99&per_page=2")
	if w.Code != http.StatusOK || len(page.Items) != 0 || !strings.Contains(w.Body.String(), `"items":[]`) || page.Links["next"] != "" {
		t.Fatalf("past the end %d %q", w.Code, w.Body.String())
	}
	w, page = x.searchPage(t, value, p1, filter, "page=9223372036854775807&per_page=250")
	if w.Code != http.StatusOK || len(page.Items) != 0 {
		t.Fatalf("largest page %d %q", w.Code, w.Body.String())
	}
}

// TestCase 67835646-d934-438c-93fc-8c671b2a05f9
func TestNativeFilterSearchUniformNotFound(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1, p3}, []string{"issue-read"}, nil)
	x.seedIssue(t, p1, catP1, ownerID, "Match", "public")
	global := x.seedFilter(t, otherID, "", "Global public", true, x.defaults())
	// Positive control: P's list offers a global public filter, and its search returns 200.
	if _, items := x.listFilters(t, value, p1); !slices.ContainsFunc(items, func(f listedFilter) bool { return f.ID == global }) {
		t.Fatalf("list does not offer the global filter: %v", names(items))
	}
	w, _ := x.searchPage(t, value, p1, global, "")
	expectStatus(t, w, http.StatusOK, "global public filter")
	// SR-394 c:80b39eff every filter the list for P offers returns 200.
	own := x.seedFilter(t, ownerID, p1, "Own private", false, x.defaults())
	public := x.seedFilter(t, otherID, p1, "Other public", true, x.defaults())
	ownGlobal := x.seedFilter(t, ownerID, "", "Own global private", false, x.defaults())
	_, items := x.listFilters(t, value, p1)
	if len(items) != 4 {
		t.Fatalf("listed %v", names(items))
	}
	for _, item := range items {
		if w, _ := x.searchPage(t, value, p1, item.ID, ""); w.Code != http.StatusOK {
			t.Fatalf("listed filter %q: search %d %q", item.Name, w.Code, w.Body.String())
		}
	}
	// SR-394 c:80b39eff missing, another user's private, another project's scope and an unmet threshold: the same 404.
	otherPrivate := x.seedFilter(t, otherID, p1, "Other private", false, x.defaults())
	otherProject := x.seedFilter(t, ownerID, p2, "P2 scope", false, x.defaults())
	reference, _ := x.searchPage(t, value, p1, "f0000000-0000-4000-8000-00000000000f", "")
	expectEnvelope(t, reference, http.StatusNotFound, "not_found", nil, "missing filter")
	same := func(label, filter string) {
		t.Helper()
		w, _ := x.searchPage(t, value, p1, filter, "")
		expectEnvelope(t, w, http.StatusNotFound, "not_found", nil, label)
		if comparable404(w) != comparable404(reference) {
			t.Fatalf("%s: %q differs from the missing filter's %q", label, comparable404(w), comparable404(reference))
		}
	}
	same("not an ID", "nope")
	same("another user's private filter", otherPrivate)
	same("another project's scope", otherProject)
	x.exec(t, "INSERT INTO "+x.schema+".workspace_filter_policies (scope, named_threshold) VALUES ('"+p1+"', 70)")
	for _, filter := range []string{own, public, ownGlobal, global} {
		same("threshold no longer met", filter)
	}
	// SR-394 c:80b39eff project refusals follow the list: 404 for a project the owner cannot see, 403 outside the token's scope.
	w, _ = x.searchPage(t, value, p3, global, "")
	expectEnvelope(t, w, http.StatusNotFound, "not_found", nil, "invisible project")
	w, _ = x.searchPage(t, value, p2, global, "")
	expectEnvelope(t, w, http.StatusForbidden, "insufficient_scope", nil, "project outside scope")
	expectInsufficientScope(t, w, "project outside scope")
}

// TestCase 5b806152-3517-4b87-8636-c125dc015842
func TestNativeFilterUnsupportedStoredDataFallsBack(t *testing.T) {
	x := openIssueFixture(t)
	value, _ := x.seed(t, ownerID, "integration", []string{p1}, []string{"issue-read"}, nil)
	for _, summary := range []string{"One", "Two", "Three"} {
		x.seedIssue(t, p1, catP1, ownerID, summary, "public")
	}
	x.seedIssue(t, p1, catP1, ownerID, "Resolved one", "public")
	x.exec(t, "UPDATE "+x.schema+".issues SET status='resolved' WHERE summary='Resolved one'")
	defaults := x.seedFilter(t, ownerID, p1, "Stored default", false, x.defaults())
	narrow := x.defaults()
	narrow.Search = "Two"
	narrowID := x.seedFilter(t, ownerID, p1, "Only Two", false, narrow)
	versionTwo := x.defaults()
	versionTwo.Version = 2
	versionTwo.Search = "Two"
	unsupported := map[string]string{
		"Top-level array":  x.seedFilter(t, ownerID, p1, "Top-level array", false, `[1, 2, 3]`),
		"String version":   x.seedFilter(t, ownerID, p1, "String version", false, `{"Version":"1","Search":"Two"}`),
		"Version 2 filter": x.seedFilter(t, ownerID, p1, "Version 2 filter", false, mustJSON(t, versionTwo)),
	}
	_, reference := x.searchPage(t, value, p1, defaults, "")
	if len(reference.Items) < 3 {
		t.Fatalf("default filter page %v", reference.ids())
	}
	if _, only := x.searchPage(t, value, p1, narrowID, ""); len(only.Items) != 1 {
		t.Fatalf("a supported filter's predicate applies: %v", only.ids())
	}
	// SR-394 c:9fce5ba4 each unsupported filter is listed like any other.
	_, items := x.listFilters(t, value, p1)
	for name, id := range unsupported {
		if !slices.ContainsFunc(items, func(f listedFilter) bool { return f.ID == id && f.Name == name }) {
			t.Fatalf("%s not listed: %v", name, names(items))
		}
		// SR-394 c:9fce5ba4 its issues route returns 200 with the same page as P's default filter.
		w, page := x.searchPage(t, value, p1, id, "")
		expectStatus(t, w, http.StatusOK, name)
		if !slices.Equal(page.ids(), reference.ids()) {
			t.Fatalf("%s page %v; want the default filter's %v", name, page.ids(), reference.ids())
		}
	}
}
