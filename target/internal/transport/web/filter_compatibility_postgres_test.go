package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

type filterDB struct {
	queueDB
	config reporting.FilterConfig
	store  reportingpostgres.FilterStore
	scope  string
}

func openFilterDB(t *testing.T) filterDB {
	t.Helper()
	return openConfiguredFilterDB(t, 20, false)
}

func openConfiguredFilterDB(t *testing.T, pageSize int, sticky bool) filterDB {
	t.Helper()
	return openConfiguredFilterDBWithActorSort(t, pageSize, sticky, nil)
}

func openConfiguredFilterDBWithActorSort(t *testing.T, pageSize int, sticky bool, labels map[string]string) filterDB {
	t.Helper()
	queue := openWorkspaceQueueDB(t)
	migration, err := os.ReadFile("../../../migrations/0006_filter_compatibility.sql")
	if err != nil {
		t.Fatal(err)
	}
	queue.exec(t, string(migration))
	queue.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+queue.schema+" TO "+queue.role)
	queue.exec(t, "GRANT INSERT (actor_id,scope,filter), UPDATE (filter) ON workspace_working_filters TO "+queue.role)
	queue.exec(t, "INSERT INTO project_actor_roles (actor_id,role_level) VALUES ($1,25),($2,10)", firstActor, secondActor)
	queue.exec(t, "UPDATE projects SET legacy_project_id=1 WHERE id=$1", pilotProject)
	config, provider := app.PilotCompatibility(pageSize, sticky)
	provider.ActorSortLabels = labels
	reader := reportingpostgres.NewQueue(queue.pool, queue.access, provider)
	queue.server.AttachQueue(reader)
	store := reportingpostgres.FilterStore{Pool: queue.pool, AuthorizeProject: queue.access.Project}
	if err := queue.server.AttachCompatibilityFilters(config, store, reader); err != nil {
		t.Fatal(err)
	}
	return filterDB{queueDB: queue, config: config, store: store, scope: "project=" + pilotProject}
}

func (db filterDB) working(t *testing.T) reporting.CompatibilityFilter {
	t.Helper()
	filter, err := db.store.Working(context.Background(), firstActor, pilotProject, db.config.Defaults(false))
	if err != nil {
		t.Fatal(err)
	}
	return filter
}

func (db filterDB) issue(t *testing.T, ordinal int, actor, summary, description, steps, extra, status, visibility string) {
	t.Helper()
	db.exec(t, `INSERT INTO issues (id, project_id,category_id,reporter_id,summary,description,steps,additional_information,
		status,resolution,visibility,created_at,updated_at,legacy_issue_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'open',$10,'2025-01-15','2025-01-15',$11)`,
		workspaceFixtureID(ordinal), pilotProject, pilotCategory, actor, summary, description, steps, extra, status, visibility, ordinal)
}

func (db filterDB) search(t *testing.T, session, text, more string) string {
	t.Helper()
	got := visit(db.server, http.MethodGet,
		searchFilterPath+"?"+db.scope+"&sort=id&dir=ASC&search="+url.QueryEscape(text)+more, "", session, filterNavigation)
	location := got.Header().Get("Location")
	if got.Code != 303 || !strings.Contains(location, "view=temporary") || !strings.Contains(location, "filter=") {
		t.Fatalf("search %q returned status %d, Location %q, body %s", text, got.Code, location, got.Body.String())
	}
	return location
}

func (db filterDB) results(t *testing.T, location, session string, ids ...int) {
	t.Helper()
	var want []string
	for _, id := range ids {
		want = append(want, workspaceFixtureID(id))
	}
	got := visit(db.server, http.MethodGet, location, "", session, nil)
	if got.Code != 200 {
		t.Fatalf("workspace %s returned %d: %s", location, got.Code, got.Body.String())
	}
	expectQueueIDs(t, got.Body.String(), want...)
}

func (db filterDB) action(t *testing.T, viewURL, session, kind string, fields url.Values) string {
	t.Helper()
	form := visit(db.server, http.MethodGet, viewURL, "", session, nil)
	tokens := regexp.MustCompile(`name="action" value="` + kind + `"><input type="hidden" name="form_token" value="([^"]+)"`).FindStringSubmatch(form.Body.String())
	if form.Code != 200 || len(tokens) != 2 {
		t.Fatalf("action form %s unavailable at %s: %d %s", kind, viewURL, form.Code, form.Body.String())
	}
	location, err := url.Parse(viewURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"view", "filter", "project"} {
		if value := location.Query().Get(name); value != "" {
			fields.Set(name, value)
		}
	}
	fields.Set("action", kind)
	fields.Set("form_token", tokens[1])
	return fields.Encode()
}

func (db filterDB) submit(t *testing.T, form, session string) string {
	t.Helper()
	got := visit(db.server, http.MethodPost, filterActionsPath, form, session, nil)
	if got.Code != 303 {
		t.Fatalf("action returned %d: %s", got.Code, got.Body.String())
	}
	return got.Header().Get("Location")
}

func (db filterDB) seedSyntax(t *testing.T) {
	t.Helper()
	db.issue(t, 701, firstActor, "Quartz synchronizes the workspace", "", "needlework steps", "", "new", "public")
	db.issue(t, 702, firstActor, "Granite changes the workspace", "Quartz synchronizes elsewhere", "", "supplemental context", "in-progress", "public")
	db.issue(t, 703, firstActor, "Quartz private reporter issue", "", "", "", "resolved", "private")
	db.issue(t, 704, secondActor, "Quartz hidden reporter issue", "", "", "", "new", "private")
	db.issue(t, 707, firstActor, "Kyanite empty issue", "", "", "", "closed", "public")
	db.exec(t, `INSERT INTO issue_notes (issue_id, legacy_note_id, author_id, note, visibility)
		VALUES ($1,7901,$4,'public lighthouse beacon alpha','public'),
		       ($1,7902,$4,'signal omega','public'),
		       ($2,7903,$4,'beacon alpha and signal omega','public'),
		       ($2,7904,$4,'personal haven','private'),
		       ($3,7905,$5,'other vault','private'),
		       ($3,7906,$4,'Neutral public comment','public')`,
		workspaceFixtureID(701), workspaceFixtureID(702), workspaceFixtureID(703), firstActor, secondActor)
}

// UR-94-0 and SR-128-0, including the supplemental syntax observations.
// Same-row matching differs from issue-level membership in each term.
func TestCompatibilityPostgresSyntaxAndTemporaryRouting(t *testing.T) {
	db := openFilterDB(t)
	db.seedSyntax(t)
	working := workspacePath + "?" + db.scope + "&view=working"
	saved := db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Granite"}}), db.session)
	db.results(t, saved, db.session, 702)

	for _, test := range []struct {
		query string
		want  []int
	}{
		{"Quartz synchronizes", []int{701, 702}},
		{`"Quartz synchronizes the workspace"`, []int{701}},
		{"'Quartz synchronizes the workspace'", []int{701}},
		{"Quartz -private", []int{701, 702}},
		{`Quartz -"synchronizes the workspace"`, []int{702, 703}},
		{"702", []int{702}},
		{"public lighthouse", []int{701}},
		{"other vault", nil},
		{"Q_artz", []int{701, 702, 703}},
		{"Quartz", []int{701, 702, 703}},
		{"quartz", nil},
		{"%Quartz", []int{701, 702, 703}},
		{"Q%rtz", []int{701, 702, 703}},
		{"%", []int{701, 702, 703, 707}},
		{"needlework steps", []int{701}},
		{"supplemental context", []int{702}},
		{"7901", []int{701}},
		{"7901.9", []int{701}},
		{"7.901e3", []int{701}},
		{"personal haven", []int{702}},
		{"alpha omega", []int{702}},
		{"alpha -omega", []int{701}},
		{"-nonexistent", []int{701, 702, 703}},
		{"Quartz -private private", []int{703}},
		{"Quartz private -private", []int{701, 702}},
	} {
		t.Run(test.query, func(t *testing.T) {
			db.results(t, db.search(t, db.session, test.query, ""), db.session, test.want...)
		})
	}
	print := db.search(t, db.session, "Quartz", "&print=1")
	if !strings.HasPrefix(print, printPath+"?") {
		t.Fatalf("print search Location %q", print)
	}
	db.results(t, print, db.session, 701, 702, 703)
	if db.working(t).Search != "Granite" {
		t.Fatal("temporary search changed working filter")
	}
	db.results(t, working, db.session, 702)
	db.results(t, saved, db.session, 702)

	secondSession, accepted, err := db.server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatalf("same-actor second session unavailable: %v", err)
	}
	other := visit(db.server, http.MethodGet, print, "", secondSession, nil)
	if other.Code != 404 || other.Body.String() != "Filter unavailable.\n" {
		t.Fatalf("other session got %d: %s", other.Code, other.Body.String())
	}
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE actor_id=$1 AND project_id=$2", firstActor, pilotProject)
	db.results(t, db.search(t, db.session, "other vault", ""), db.session, 703)
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE actor_id=$1 AND project_id=$2", firstActor, pilotProject)
	db.results(t, db.search(t, db.session, "other vault", ""), db.session)
}

func TestCompatibilityPostgresWorkingActionsAndSummary(t *testing.T) {
	db := openFilterDB(t)
	db.seedSyntax(t)
	working := workspacePath + "?" + db.scope + "&view=working"
	fresh := db.action(t, working, db.session, "fresh", url.Values{"search": {"Quartz"}, "status[]": {"10", "50"}})
	first := db.submit(t, fresh, db.session)
	db.results(t, first, db.session, 702, 701)
	merge := db.action(t, first, db.session, "merge", url.Values{"status[]": {"50"}})
	second := db.submit(t, merge, db.session)
	if first == second {
		t.Fatal("persistent snapshots reused a key")
	}
	db.results(t, second, db.session, 702)
	db.results(t, first, db.session, 702, 701)
	if current := db.working(t); current.Search != "Quartz" || !slices.Equal(current.Numbers["status"], []int64{50}) {
		t.Fatalf("persisted second filter = %#v", current)
	}

	temporary := db.search(t, db.session, "Granite", "")
	changing := db.action(t, temporary, db.session, "merge", url.Values{"search": {"Quartz"}})
	changed := db.submit(t, changing, db.session)
	if changed != temporary {
		t.Fatalf("temporary merge allocated a different key: %q, %q", temporary, changed)
	}
	db.results(t, changed, db.session, 701, 702, 703)
	if current := db.working(t); !slices.Equal(current.Numbers["status"], []int64{50}) {
		t.Fatalf("temporary merge changed working row: %#v", current.Numbers["status"])
	}

	config := db.config.Defaults(false)
	config.Search = "Granite"
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	named := "94100000-0000-4000-8000-000000000033"
	hidden := "94100000-0000-4000-8000-000000000034"
	db.exec(t, `INSERT INTO workspace_named_filters (id,owner_id,scope,name,is_public,filter)
		VALUES ($1,$3,$4,'Public fixture',true,$5),($2,$3,$4,'Hidden fixture',false,$5)`,
		named, hidden, secondActor, pilotProject, string(raw))
	restore := db.action(t, working, db.session, "restore", url.Values{"named_filter": {named}, "destination": {"print"}})
	print := db.submit(t, restore, db.session)
	db.results(t, print, db.session, 702)
	for _, unavailable := range []string{hidden, "94100000-0000-4000-8000-000000000035"} {
		restore := db.action(t, working, db.session, "restore", url.Values{"named_filter": {unavailable}})
		got := visit(db.server, http.MethodPost, filterActionsPath, restore, db.session, nil)
		if got.Code != 404 || got.Body.String() != "Filter unavailable.\n" || db.working(t).Search != "Granite" {
			t.Fatalf("hidden or absent restore returned %d %s", got.Code, got.Body.String())
		}
	}
	result := visit(db.server, http.MethodPost, filterActionsPath, fresh, db.session, func(r *http.Request) {
		r.Header.Set("Origin", "https://other.invalid")
	})
	if result.Code != 403 || db.working(t).Search != "Granite" {
		t.Fatalf("invalid origin changed working state, HTTP %d", result.Code)
	}
	result = visit(db.server, http.MethodPost, filterActionsPath, strings.Replace(fresh, "action=fresh", "action=merge", 1), db.session, nil)
	if result.Code != 403 || db.working(t).Search != "Granite" {
		t.Fatalf("wrong action token changed working state, HTTP %d", result.Code)
	}

	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	summaryForm := db.action(t, working, db.session, "fresh", url.Values{"status[]": {"10"}, "destination": {"summary"}})
	summary := db.submit(t, summaryForm, db.session)
	if summary != summaryPath+"?"+db.scope || !slices.Equal(db.working(t).Numbers["status"], []int64{10}) {
		t.Fatalf("persistent summary Location %s or state incorrect", summary)
	}
	result = visit(db.server, http.MethodGet, summary, "", db.session, nil)
	if result.Code != 200 || !strings.Contains(result.Body.String(), `data-summary-status="closed" data-open="0" data-resolved="0" data-closed="1">1`) ||
		!strings.Contains(result.Body.String(), `data-summary-status="resolved" data-open="0" data-resolved="1" data-closed="0">1`) {
		t.Fatalf("unkeyed summary did not show authorized defaults, HTTP %d %s", result.Code, result.Body.String())
	}
	closed := db.search(t, db.session, "", "&status%5B%5D=90")
	keyed := strings.Replace(closed, workspacePath+"?", summaryPath+"?", 1)
	result = visit(db.server, http.MethodGet, keyed, "", db.session, nil)
	if result.Code != 200 || strings.Count(result.Body.String(), "data-summary-status=") != 1 ||
		!strings.Contains(result.Body.String(), `data-summary-status="closed" data-open="0" data-resolved="0" data-closed="1">1`) {
		t.Fatalf("keyed closed summary: %d %s", result.Code, result.Body.String())
	}
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	for _, route := range []string{summary, keyed, keyed + "&filter=conflict"} {
		result = visit(db.server, http.MethodGet, route, "", db.session, nil)
		if result.Code != 403 || result.Body.String() != "Summary unavailable.\n" {
			t.Fatalf("summary threshold precedence at %s: %d %s", route, result.Code, result.Body.String())
		}
	}

	var unchanged bool
	if err := db.admin.QueryRow(context.Background(), "SELECT filter=$2::jsonb FROM workspace_named_filters WHERE id=$1", named, string(raw)).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("named filter changed: %v, %v", unchanged, err)
	}
}

// Target criterion 183e0039-58c5-5730-960b-4e4767dc4e02 and TestCase
// 078f2695-4983-41be-9082-f73d325f648a observe literal and UUID filtering.
func TestOrdinaryPostgresFiltersRemainLiteralAndAuthorized(t *testing.T) {
	db := openFilterDB(t)
	db.seedSyntax(t)
	db.issue(t, 710, firstActor, "MÜNCHEN 100%_ rollout", "", "", "", "new", "public")
	db.issue(t, 711, firstActor, "MÜNCHEN 100XX rollout", "", "", "", "new", "public")
	db.issue(t, 712, secondActor, "MÜNCHEN 100%_ rollout", "", "", "", "new", "private")
	ordinary := workspacePath + "?" + db.scope
	db.results(t, ordinary+"&status=new&q="+url.QueryEscape("münchen\u2003100%_"), db.session, 710)
	db.results(t, ordinary+"&q="+workspaceFixtureID(710), db.session, 710)
	db.results(t, ordinary+"&q="+workspaceFixtureID(712), db.session)
	db.results(t, ordinary+"&q="+workspaceFixtureID(799), db.session)
	db.issue(t, 1710, firstActor, "Numeric fragment control", "", "", "", "resolved", "public")
	db.results(t, ordinary+"&q=710", db.session, 1710, 710)
	db.results(t, ordinary+"&q=Quartz&status=in-progress", db.session, 702)
	db.insert(t, 1750, publicProject, foreignCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.exec(t, "UPDATE issues SET summary='Quartz other authorized project' WHERE id=$1", workspaceFixtureID(1750))
	db.results(t, workspacePath+"?project="+publicProject+"&q=Quartz", db.session, 1750)
	db.results(t, ordinary+"&q=Quartz&status=new", db.session, 701)
	got := visit(db.server, http.MethodGet, ordinary+"&q=%FF", "", db.session, nil)
	if got.Code != 400 || got.Body.String() != "Invalid issue filter.\n" {
		t.Fatalf("malformed q = %d %s", got.Code, got.Body.String())
	}
	var count int
	if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_working_filters").Scan(&count); err != nil || count != 0 {
		t.Fatalf("ordinary GET wrote filter rows: %d, %v", count, err)
	}
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	revoked := visit(db.server, http.MethodGet, ordinary+"&q=Quartz", "", db.session, nil)
	if revoked.Code != 404 || revoked.Body.String() != "Project unavailable.\n" {
		t.Fatalf("ordinary view after membership removal = %d %q", revoked.Code, revoked.Body.String())
	}
}

// SR-128-0 holds the first SQL snapshot before the twenty-first matching issue
// is committed. A READ COMMITTED break incorrectly creates Next on the held response.
func TestOrdinaryPostgresFiltersShareSnapshotWithContinuation(t *testing.T) {
	checkOrdinaryFilterSnapshotContinuation(t, false)
}

func TestOrdinaryPostgresFiltersContinuationReadCommittedBreak(t *testing.T) {
	checkOrdinaryFilterSnapshotContinuation(t, true)
}

func checkOrdinaryFilterSnapshotContinuation(t *testing.T, breakSnapshot bool) {
	t.Helper()
	db := openFilterDB(t)
	for ordinal := 801; ordinal <= 820; ordinal++ {
		db.issue(t, ordinal, firstActor, "Quartz match", "", "", "", "new", "public")
	}
	db.issue(t, 850, firstActor, "Granite decoy", "", "", "", "new", "public")
	db.issue(t, 851, secondActor, "Quartz other reporter private", "", "", "", "new", "private")

	afterFirst := make(chan struct{})
	continueQuery := make(chan struct{})
	original := db.access.Project
	block := true
	db.access.Project = func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
		if block && breakSnapshot {
			if _, err := tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"); err != nil {
				return projects.Project{}, err
			}
		}
		project, err := original(ctx, tx, actor, scope)
		if block {
			block = false
			close(afterFirst)
			select {
			case <-continueQuery:
			case <-ctx.Done():
				return projects.Project{}, ctx.Err()
			}
		}
		return project, err
	}
	_, provider := app.PilotCompatibility(20, false)
	db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, db.access, provider))
	path := workspacePath + "?" + db.scope + "&status=new&q=Quartz"

	requested := make(chan *httptest.ResponseRecorder, 1)
	go func() { requested <- visit(db.server, http.MethodGet, path, "", db.session, nil) }()
	select {
	case <-afterFirst:
	case earlier := <-requested:
		t.Fatalf("request exited before SQL snapshot barrier: %d %s", earlier.Code, earlier.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot SQL did not reach the barrier")
	}
	db.issue(t, 821, firstActor, "Quartz newest", "", "", "", "new", "public")
	db.exec(t, "UPDATE issues SET created_at='2025-01-16' WHERE id=$1", workspaceFixtureID(821))
	close(continueQuery)
	var held *httptest.ResponseRecorder
	select {
	case held = <-requested:
	case <-time.After(5 * time.Second):
		t.Fatal("held request did not complete")
	}
	var heldIDs []string
	for ordinal := 820; ordinal >= 801; ordinal-- {
		heldIDs = append(heldIDs, workspaceFixtureID(ordinal))
	}
	wantNext := `rel="next" href="/workspace?page=2&amp;project=` + pilotProject + `&amp;q=Quartz&amp;status=new"`
	if breakSnapshot {
		if held.Code != 200 || !strings.Contains(held.Body.String(), wantNext) ||
			!strings.Contains(held.Body.String(), `id="count-new">22`) {
			t.Fatalf("READ COMMITTED break did not expose a premature Next and count: HTTP %d", held.Code)
		}
		expectQueueIDs(t, held.Body.String(), append([]string{workspaceFixtureID(821)}, heldIDs[:19]...)...)
		return
	}
	if held.Code != 200 || strings.Contains(held.Body.String(), "rel=\"next\"") ||
		!strings.Contains(held.Body.String(), `id="count-new">21`) ||
		!strings.Contains(held.Body.String(), "Select an issue.") {
		t.Fatalf("held snapshot changed its count, continuation or inspector: HTTP %d", held.Code)
	}
	expectQueueIDs(t, held.Body.String(), heldIDs...)

	fresh := visit(db.server, http.MethodGet, path, "", db.session, nil)
	if fresh.Code != 200 || !strings.Contains(fresh.Body.String(), wantNext) ||
		!strings.Contains(fresh.Body.String(), `id="count-new">22`) {
		t.Fatalf("fresh snapshot failed to show count and canonical Next: HTTP %d", fresh.Code)
	}
	expectQueueIDs(t, fresh.Body.String(), append([]string{workspaceFixtureID(821)}, heldIDs[:19]...)...)
	db.results(t, path+"&page=2", db.session, 801)
}

func TestCompatibilityPostgresDisjointConcurrentMergesAndForcedTemporary(t *testing.T) {
	db := openFilterDB(t)
	db.seedSyntax(t)
	other, accepted, err := db.server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatalf("same-actor different session unavailable: %v", err)
	}
	working := workspacePath + "?" + db.scope + "&view=working"
	old := db.submit(t, db.action(t, working, db.session, "fresh", url.Values{"search": {"Quartz"}}), db.session)
	db.results(t, old, db.session, 703, 702, 701)
	submitTogether := func(first, second, firstSession, secondSession string) [2]string {
		t.Helper()
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 2)
		for _, action := range []struct{ body, session string }{{first, firstSession}, {second, secondSession}} {
			go func() {
				<-start
				results <- visit(db.server, http.MethodPost, filterActionsPath, action.body, action.session, nil)
			}()
		}
		close(start)
		var locations [2]string
		for i := range locations {
			next := <-results
			if next.Code != 303 {
				t.Fatalf("concurrent merge returned %d %s", next.Code, next.Body.String())
			}
			locations[i] = next.Header().Get("Location")
		}
		return locations
	}
	submitTogether(
		db.action(t, working, db.session, "merge", url.Values{"status[]": {"80"}}),
		db.action(t, working, other, "merge", url.Values{"severity[]": {"20"}}), db.session, other,
	)
	value := db.working(t)
	if value.Numbers["status"][0] != 80 || value.Numbers["severity"][0] != 20 {
		t.Fatalf("concurrent actor/scope writes lost a selector: %v", value.Numbers)
	}
	db.results(t, old, db.session, 703, 702, 701)

	temp := db.search(t, db.session, "Quartz", "")
	pair := submitTogether(
		db.action(t, temp, db.session, "merge", url.Values{"status[]": {"10"}}),
		db.action(t, temp, db.session, "merge", url.Values{"severity[]": {"50"}}), db.session, db.session,
	)
	if pair[0] != temp || pair[1] != temp {
		t.Fatalf("concurrent temporary updates changed key: %v", pair)
	}
	key, _ := url.Parse(temp)
	state, err := db.server.compatibilityFilters.state.Resolve(db.session, firstActor, pilotProject, key.Query().Get("filter"))
	if err != nil || state.Filter.Numbers["status"][0] != 10 || state.Filter.Numbers["severity"][0] != 50 {
		t.Fatalf("concurrent temporary updates lost a selector: %v, %v", state.Filter.Numbers, err)
	}
	db.results(t, temp, db.session, 701)

	ineligibleScope := workspacePath + "?project=" + publicProject + "&view=working"
	forced := db.submit(t, db.action(t, ineligibleScope, db.otherSession, "fresh",
		url.Values{"search": {"Quartz"}, "temporary": {"false"}}), db.otherSession)
	if !strings.Contains(forced, "view=temporary") {
		t.Fatalf("ineligible actor got persistent response: %q", forced)
	}
	var rows int
	if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_working_filters WHERE actor_id=$1", secondActor).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("ineligible actor stored %d rows: %v", rows, err)
	}
}

func TestCompatibilityPostgresTypedCustomSelections(t *testing.T) {
	db := openFilterDB(t)
	db.seedSyntax(t)
	config, provider := app.PilotCompatibility(20, false)
	config.CustomFields = map[string]reporting.CustomRegistration{
		"94111": {Type: reporting.CustomEnum, Options: []string{"Blue", "Green", "Red"}},
		"94112": {Type: reporting.CustomDate},
	}
	provider.Config = config
	reader := reportingpostgres.NewQueue(db.pool, db.access, provider)
	db.server.AttachQueue(reader)
	if err := db.server.AttachCompatibilityFilters(config, db.store, reader); err != nil {
		t.Fatal(err)
	}
	db.exec(t, `INSERT INTO issue_custom_filter_fields (project_id, legacy_field_id, kind)
		VALUES ($1,94111,'enum'),($1,94112,'date')`, pilotProject)
	db.exec(t, `INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,choices)
		VALUES ($1,94111,ARRAY['Blue','Green']),($2,94111,ARRAY['Red'])`,
		workspaceFixtureID(701), workspaceFixtureID(702))
	db.exec(t, `INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,epoch_date)
		VALUES ($1,94112,1735689600),($2,94112,1735776000)`, workspaceFixtureID(701), workspaceFixtureID(702))
	for _, example := range []struct {
		selected string
		ids      []int
	}{
		{"&custom_field_94111%5B%5D=Blue", []int{701}},
		{"&custom_field_94111%5B%5D=Green", []int{701}},
		{"&custom_field_94111%5B%5D=Red", []int{702}},
		{"&custom_field_94111%5B%5D=Green&custom_field_94111%5B%5D=Red", []int{701, 702}},
		{"&custom_field_94111%5B%5D=-2", []int{703, 707}},
		{"&custom_field_94112_control=2&custom_field_94112_start_timestamp=1735689600&custom_field_94112_end_timestamp=1735775999", []int{701}},
	} {
		db.results(t, db.search(t, db.session, "", example.selected), db.session, example.ids...)
	}
	db.exec(t, "UPDATE issue_custom_filter_fields SET read_threshold=55 WHERE legacy_field_id=94111")
	db.results(t, db.search(t, db.session, "", "&custom_field_94111=Blue"), db.session)
}

type membershipRevoker struct {
	projects.Reader
	revoke      func()
	afterChecks int
}

func (r *membershipRevoker) Lookup(ctx context.Context, actor, scope string) (projects.Project, error) {
	project, err := r.Reader.Lookup(ctx, actor, scope)
	if err == nil && r.revoke != nil {
		r.afterChecks--
	}
	if err == nil && r.revoke != nil && r.afterChecks == 0 {
		revoke := r.revoke
		r.revoke = nil
		revoke()
	}
	return project, err
}

func TestCompatibilityScalarStatusAndPostGuardProjectWithdrawal(t *testing.T) {
	t.Run("signed scalar status", func(t *testing.T) {
		db := openFilterDB(t)
		seedCoreSearch(t, db)
		working := workspacePath + "?" + db.scope + "&view=working"
		field := db.action(t, working, db.session, "fresh", url.Values{"status": {"10"}})
		path := db.submit(t, field, db.session)
		db.results(t, path, db.session, 701)
		if current := db.working(t); !slices.Equal(current.Numbers["status"], []int64{10}) {
			t.Fatalf("signed scalar status = %v", current.Numbers["status"])
		}
	})
	for _, flow := range []string{"persistent", "persistent transaction", "temporary", "temporary search"} {
		t.Run(flow, func(t *testing.T) {
			db := openFilterDB(t)
			seedCoreSearch(t, db)
			working := workspacePath + "?" + db.scope + "&view=working"
			fields := url.Values{"search": {"Quartz"}}
			if flow == "temporary" {
				fields.Set("temporary", "true")
			}
			body := db.action(t, working, db.session, "fresh", fields)
			afterChecks := 1
			if flow == "persistent transaction" {
				afterChecks = 2
			}
			db.server.AttachProjects(&membershipRevoker{Reader: db.server.projects, afterChecks: afterChecks, revoke: func() {
				db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
			}})
			var result *httptest.ResponseRecorder
			if flow == "temporary search" {
				result = visit(db.server, http.MethodGet, searchFilterPath+"?"+db.scope+"&search=Quartz", "", db.session, filterNavigation)
			} else {
				result = visit(db.server, http.MethodPost, filterActionsPath, body, db.session, nil)
			}
			if result.Code != 404 || result.Body.String() != "Project unavailable.\n" || result.Header().Get("Location") != "" {
				t.Fatalf("post-guard withdrawal = %d %q", result.Code, result.Body.String())
			}
			var rows int
			if err := db.pool.QueryRow(context.Background(), "SELECT count(*) FROM workspace_working_filters").Scan(&rows); err != nil || rows != 0 {
				t.Fatalf("post-guard withdrawal wrote %d rows: %v", rows, err)
			}
		})
	}
}

// Target requirement 1b9b3e35-0e48-4134-9b17-7be0f97c88f1,
// criterion 5fbc18b6-ffa4-5ddb-8a1e-26fa782104df,
// TestCase aef1e254-7f94-4a57-a9df-15ce37e8cf6d.
func TestOrdinaryWorkspaceURLControls(t *testing.T) {
	db := openFilterDB(t)
	db.issue(t, 721, firstActor, "Quartz new", "", "", "", "new", "public")
	db.issue(t, 722, firstActor, "Quartz resolved", "", "", "", "resolved", "public")
	db.issue(t, 723, firstActor, "Granite new", "", "", "", "new", "public")
	db.issue(t, 724, secondActor, "Quartz hidden", "", "", "", "new", "private")
	workingURL := workspacePath + "?" + db.scope + "&view=working"
	db.submit(t, db.action(t, workingURL, db.session, "fresh", url.Values{"search": {"Granite"}}), db.session)
	frozen := db.working(t)

	base := workspacePath + "?" + db.scope
	firstURL := base + "&q=Quartz&status=new&issue=" + workspaceFixtureID(721)
	selected := visit(db.server, http.MethodGet, firstURL, "", db.session, nil)
	if selected.Code != 200 || !strings.Contains(selected.Body.String(), "Quartz new") {
		t.Fatalf("ordinary filtered navigation returned %d %s", selected.Code, selected.Body.String())
	}
	expectQueueIDs(t, selected.Body.String(), workspaceFixtureID(721))
	form := regexp.MustCompile(`(?s)<form action="/workspace" method="get" aria-label="Filter issues">(.*?)</form>`).FindStringSubmatch(selected.Body.String())
	if len(form) != 2 || !strings.Contains(form[1], `name="q" value="Quartz"`) ||
		!strings.Contains(form[1], `name="project" value="`+pilotProject+`"`) ||
		!strings.Contains(form[1], `value="new" selected`) ||
		strings.Contains(form[1], `name="page"`) || strings.Contains(form[1], `name="issue"`) ||
		!strings.Contains(form[1], `href="`+base+`">Reset filters</a>`) {
		t.Fatalf("ordinary controls retained the wrong URL state: %v", form)
	}

	changed := visit(db.server, http.MethodGet, base+"&q=Quartz&status=resolved", "", db.session, nil)
	if changed.Code != 200 || !strings.Contains(changed.Body.String(), "Select an issue.") {
		t.Fatalf("new filter did not clear the inspector: %d %s", changed.Code, changed.Body.String())
	}
	expectQueueIDs(t, changed.Body.String(), workspaceFixtureID(722))
	back := visit(db.server, http.MethodGet, firstURL, "", db.session, nil)
	expectQueueIDs(t, back.Body.String(), workspaceFixtureID(721))
	reset := visit(db.server, http.MethodGet, base, "", db.session, nil)
	expectQueueIDs(t, reset.Body.String(), workspaceFixtureID(723), workspaceFixtureID(722), workspaceFixtureID(721))
	for _, response := range []*httptest.ResponseRecorder{selected, changed, back, reset} {
		for _, cookie := range response.Result().Cookies() {
			if cookie.Name != navigationCookie {
				t.Fatalf("ordinary workspace changed a nonnavigation cookie %q", cookie.Name)
			}
		}
	}
	if current := db.working(t); !reflect.DeepEqual(frozen, current) {
		t.Fatal("ordinary URL changes mutated the working preferences")
	}
}
