package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const (
	publicProject    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	disabledProject  = "66666666-6666-4666-8666-666666666666"
	otherPrivate     = "77777777-7777-4777-8777-777777777777"
	zeroProject      = "88888888-8888-4888-8888-888888888888"
	secondCategory   = "55555555-5555-4555-8555-555555555555"
	foreignCategory  = "99999999-9999-4999-8999-999999999999"
	disabledCategory = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	accentedCategory = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	firstActor       = "actor-fixture-1"
	secondActor      = "actor-fixture-2"
)

func projectDB(t *testing.T) (*reportingDB, *projectstore.Reader) {
	t.Helper()
	db := openReportingDB(t)
	db.exec(t, `INSERT INTO projects (id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility) VALUES
		($1,'Case intake',true,false,'triage','unresolved','private'),
		($2,'Common queue',true,true,'new','open','public'),
		($3,'Disabled project',false,true,'new','open','public'),
		($4,'Another private project',true,false,'new','open','private'),
		($5,'Empty queue',true,true,'new','open','public')`, pilotProject, publicProject, disabledProject, otherPrivate, zeroProject)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id) VALUES ($1,$2),($3,$4)`, pilotProject, firstActor, otherPrivate, secondActor)
	db.exec(t, `INSERT INTO project_categories (id,project_id,name,enabled,default_handler_id) VALUES
		($1,$2,'Control',true,NULL),($3,$2,'Handler assigned',true,'fixture-handler'),
		($4,$2,'Control',true,NULL),($5,$6,'Control',true,NULL),
		($7,$2,'Disabled category',false,NULL),($8,$2,'Éclair',true,NULL)`,
		pilotCategory, pilotProject, badCategory, secondCategory, foreignCategory, publicProject, disabledCategory, accentedCategory)
	return db, projectstore.New(db.pool)
}

func verifyProjectSessions(t *testing.T) (*Server, string, string) {
	t.Helper()
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := identity.New([]identity.Account{
		{ID: firstActor, Username: "reporter", Verifier: string(hash), Enabled: true},
		{ID: secondActor, Username: "observer", Verifier: string(hash), Enabled: true},
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	token := func(username string) string {
		token, ok, err := sessions.Begin(username, testPassword, "")
		if err != nil || !ok {
			t.Fatalf("fixture session failed for %s", username)
		}
		return token
	}
	return New(sessions, testAuthority, testOrigin), token("reporter"), token("observer")
}

// SR-324-0 TestCase 471b4537-9206-4792-a65f-cb4ef7ec3eff.
func TestProjectReaderVisibility(t *testing.T) {
	db, reader := projectDB(t)
	ctx := context.Background()
	for _, tc := range []struct {
		actor string
		ids   []string
	}{
		{firstActor, []string{pilotProject, publicProject, zeroProject}},
		{secondActor, []string{otherPrivate, publicProject, zeroProject}},
	} {
		got, err := reader.List(ctx, tc.actor)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, p := range got {
			ids = append(ids, p.ID)
		}
		if !reflect.DeepEqual(ids, tc.ids) {
			t.Fatalf("actor %s saw %v, want %v", tc.actor, ids, tc.ids)
		}
	}
	for _, projectID := range []string{pilotProject, disabledProject, newIssue} {
		if got, err := reader.Lookup(ctx, secondActor, projectID); !errors.Is(err, projects.ErrUnavailable) || got.ID != "" {
			t.Fatalf("private, missing or disabled project disclosed: %v %v", got, err)
		}
	}
	var writable bool
	if err := db.pool.QueryRow(ctx, `SELECT has_table_privilege('projects','INSERT') OR
		has_table_privilege('project_members','DELETE') OR has_table_privilege('project_categories','UPDATE')`).Scan(&writable); err != nil || writable {
		t.Fatalf("project runtime role may mutate fixture config or its grants could not be checked: %v", err)
	}
}

// UR-267-0 TestCases 5d82ec83-2eaf-4a32-970b-718821629f9e and ac509cbf-821d-45a3-8b0b-ad61af866618.
func TestProjectChooserPostgres(t *testing.T) {
	db, reader := projectDB(t)
	server, reporter, observer := verifyProjectSessions(t)
	server.AttachProjects(reader)
	chooser := visit(server, http.MethodGet, chooserPath, "", reporter, nil)
	expectResponse(t, chooser, 200, "")
	for _, id := range []string{pilotProject, publicProject, zeroProject} {
		if !strings.Contains(chooser.Body.String(), id) {
			t.Fatalf("chooser omitted allowed project %s", id)
		}
	}
	for _, id := range []string{disabledProject, otherPrivate} {
		if strings.Contains(chooser.Body.String(), id) {
			t.Fatalf("chooser disclosed project %s", id)
		}
	}
	selectPath := chooserPath + "/" + pilotProject + "/select"
	workspace := workspacePath + "?project=" + pilotProject
	expectResponse(t, visit(server, http.MethodGet, selectPath+"?issue="+newIssue+"&q=old", "", reporter, nil), 303, workspace)
	selected := visit(server, http.MethodGet, workspace+"&unknown=%ZZ", "", reporter, nil)
	expectResponse(t, selected, 200, "")
	if !strings.Contains(selected.Body.String(), "Case intake") || selected.Header().Get("Set-Cookie") != "" {
		t.Fatal("workspace did not reconstruct project context without a preference cookie")
	}
	refuse := func(target, token string) {
		t.Helper()
		w := visit(server, http.MethodGet, target, "", token, nil)
		expectResponse(t, w, 404, "")
		if w.Body.String() != "Project unavailable.\n" || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("project refusal differed for %s", target)
		}
	}
	refuse(selectPath, observer)
	refuse(workspace, observer)
	for _, target := range []string{disabledProject, newIssue, otherPrivate, strings.ToUpper(publicProject)} {
		refuse(chooserPath+"/"+target+"/select", reporter)
		refuse(workspacePath+"?project="+target, reporter)
	}
	for _, query := range []string{"project=", "project", "project=" + pilotProject + "&project=" + publicProject} {
		refuse(workspacePath+"?"+query, reporter)
	}
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1", pilotProject)
	refuse(selectPath, reporter)
	refuse(workspace, reporter)
	db.exec(t, "UPDATE projects SET enabled=false")
	empty := visit(server, http.MethodGet, chooserPath, "", reporter, nil)
	expectResponse(t, empty, 200, "")
	if !strings.Contains(empty.Body.String(), "<p>No accessible projects</p>") || strings.Contains(empty.Body.String(), "/select") {
		t.Fatal("empty directory emitted a selection link or omitted the empty state")
	}
}

// UR-269-0 and SR-326-0 TestCases e8b0d682-c6e3-49c5-8599-329874928021,
// 40a84eac-3796-4baf-9ddd-7e2ead291e53 and a407908e-9b06-41a6-a853-d71735f79b2a.
func TestReportOptionsPostgres(t *testing.T) {
	db, reader := projectDB(t)
	server, reporter, observer := verifyProjectSessions(t)
	server.AttachReportOptions(reader)
	adapter := app.ReportingProjects{Reader: reader}

	listener := httptest.NewTLSServer(server)
	t.Cleanup(listener.Close)
	request, err := http.NewRequest(http.MethodGet, listener.URL+optionsPrefix+publicProject+"/report-options", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = testAuthority
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: observer})
	response, err := listener.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	want := fmt.Sprintf("{\"projectId\":%q,\"categories\":[{\"id\":%q,\"name\":\"Control\"}]}\n", publicProject, foreignCategory)
	if readErr != nil || response.StatusCode != 200 || string(data) != want || response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("canonical listener response %d %q, want %q (read error %v)", response.StatusCode, data, want, readErr)
	}

	for _, tc := range []struct {
		id, token string
		want      string
		status    int
	}{
		{pilotProject, reporter, `[{"id":"` + pilotCategory + `","name":"Control"},{"id":"` + secondCategory + `","name":"Control"},{"id":"` + accentedCategory + `","name":"Éclair"}]`, 200},
		{publicProject, observer, `[{"id":"` + foreignCategory + `","name":"Control"}]`, 200},
		{zeroProject, observer, `[]`, 200},
		{pilotProject, observer, "project_unavailable", 404},
		{newIssue, reporter, "project_unavailable", 404},
		{disabledProject, reporter, "project_unavailable", 404},
		{pilotProject, "", "session_required", 401},
	} {
		path := optionsPrefix + tc.id + "/report-options"
		got := visit(server, http.MethodGet, path, "", tc.token, nil)
		expectResponse(t, got, tc.status, "")
		want := fmt.Sprintf("{\"error\":%q}\n", tc.want)
		if tc.status == 200 {
			want = fmt.Sprintf("{\"projectId\":%q,\"categories\":%s}\n", tc.id, tc.want)
		}
		if got.Body.String() != want || got.Header().Get("Content-Type") != "application/json; charset=utf-8" || got.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("options %s returned %q; want %q", path, got.Body.String(), want)
		}
	}
	for _, tc := range []struct {
		id   string
		want issues.InitialState
	}{
		{pilotProject, issues.InitialState{Status: "triage", Resolution: "unresolved", Visibility: "private"}},
		{publicProject, issues.InitialState{Status: "new", Resolution: "open", Visibility: "public"}},
	} {
		p, err := adapter.ReportProject(context.Background(), firstActor, tc.id)
		if err != nil || p.Initial != tc.want {
			t.Fatalf("project %s returned the wrong initial defaults: %v %v", tc.id, p.Initial, err)
		}
	}
	if err := server.AttachReporting(issues.NewReporting(adapter, db.store)); err != nil {
		t.Fatal(err)
	}
	report, body := getReportForm(t, server, reporter)
	if !strings.Contains(body, pilotCategory) || strings.Contains(body, badCategory) || strings.Contains(body, disabledCategory) || strings.Contains(body, foreignCategory) {
		t.Fatal("deployed form differs from project category eligibility")
	}
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1", pilotProject)
	refused := visit(server, http.MethodPost, "/workspace/issues", report.Encode(), reporter, nil)
	expectResponse(t, refused, 403, "")
	if !strings.Contains(refused.Body.String(), "report_forbidden") {
		t.Fatal("withdrawn membership must forbid submission")
	}
	db.counts(t, 0)
	refused = visit(server, http.MethodGet, optionsPrefix+pilotProject+"/report-options", "", reporter, nil)
	expectResponse(t, refused, 404, "")
	if refused.Body.String() != "{\"error\":\"project_unavailable\"}\n" {
		t.Fatal("withdrawn membership returned options")
	}
	db.exec(t, "INSERT INTO project_members (project_id,actor_id) VALUES ($1,$2)", pilotProject, firstActor)
	report, _ = getReportForm(t, server, reporter)
	for _, ineligible := range []string{badCategory, disabledCategory, foreignCategory, newIssue} {
		report.Set("category", ineligible)
		refused = visit(server, http.MethodPost, "/workspace/issues", report.Encode(), reporter, nil)
		expectResponse(t, refused, 422, "")
		if !strings.Contains(refused.Body.String(), "category_invalid") {
			t.Fatal("ineligible category must be refused")
		}
		db.counts(t, 0)
	}

	for _, tc := range []struct {
		project, category string
		want              issues.InitialState
	}{
		{pilotProject, pilotCategory, issues.InitialState{Status: "triage", Resolution: "unresolved", Visibility: "private"}},
		{publicProject, foreignCategory, issues.InitialState{Status: "new", Resolution: "open", Visibility: "public"}},
	} {
		input, _ := getProjectReportForm(t, server, reporter, tc.project, tc.category)
		saved := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), reporter, nil)
		var issueID string
		var initial issues.InitialState
		err := db.admin.QueryRow(context.Background(), `SELECT id::text,status,resolution,visibility
			FROM issues WHERE project_id=$1::uuid AND category_id=$2::uuid`, tc.project, tc.category).Scan(
			&issueID, &initial.Status, &initial.Resolution, &initial.Visibility)
		if err != nil || initial != tc.want {
			t.Fatalf("report returned %d and stored project defaults %v, want %v (storage error %v)", saved.Code, initial, tc.want, err)
		}
		expectResponse(t, saved, 303, workspacePath+"?project="+tc.project+"&issue="+issueID)
	}
	db.counts(t, 2)
}

func TestReportOptionsAtFixtureScaleAndDatabaseFailure(t *testing.T) {
	db, reader := projectDB(t)
	db.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled)
		SELECT gen_random_uuid(), $1::uuid, 'Fixture ' || lpad(n::text,2,'0'), true
		FROM generate_series(1,49) AS n`, publicProject)
	options, err := reader.ReportOptions(context.Background(), firstActor, publicProject)
	if err != nil || len(options.Categories) != 50 || options.Categories[0].ID != foreignCategory || options.Categories[49].Name != "Fixture 49" {
		t.Fatalf("expected all 50 sorted fixture categories; returned %d and %v", len(options.Categories), err)
	}
	server, reporter, _ := verifyProjectSessions(t)
	server.AttachReportOptions(reader)
	db.exec(t, "REVOKE SELECT ON project_categories FROM "+db.role)
	refused := visit(server, http.MethodGet, optionsPrefix+publicProject+"/report-options", "", reporter, nil)
	expectResponse(t, refused, 500, "")
	if refused.Body.String() != "{\"error\":\"options_unavailable\"}\n" {
		t.Fatal("storage failure disclosed options or returned a success")
	}
}
