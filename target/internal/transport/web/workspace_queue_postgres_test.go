package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

type queueDB struct {
	*reportingDB
	server                *Server
	access                reportingpostgres.QueueAccess
	session, otherSession string
}

func openWorkspaceQueueDB(t *testing.T) queueDB {
	t.Helper()
	db, projectReader := projectDB(t)
	ctx := context.Background()
	for _, migration := range []struct{ file, relation string }{
		{"0004_issue_read_policy.sql", "project_issue_read_policies"},
		{"0005_queue_presentation.sql", "reporting_queue_settings"},
	} {
		var exists bool
		if err := db.admin.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", migration.relation).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if !exists {
			sql, err := os.ReadFile("../../../migrations/" + migration.file)
			if err != nil {
				t.Fatal(err)
			}
			db.exec(t, string(sql))
		}
	}
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	server, session, other := verifyProjectSessions(t)
	server.AttachProjects(projectReader)
	server.AttachReportOptions(projectReader)
	if err := server.AttachReporting(issues.NewReporting(app.ReportingProjects{Reader: projectReader}, db.store)); err != nil {
		t.Fatal(err)
	}
	reader := issuepostgres.NewIssueReader(db.pool, projectReader, app.IssueProfiles{Identity: server.sessions})
	access := app.QueueAccess(projectReader, reader)
	server.AttachQueue(reportingpostgres.NewQueue(db.pool, access, nil))
	return queueDB{db, server, access, session, other}
}

func workspaceFixtureID(i int) string {
	return fmt.Sprintf("94000000-0000-4000-8000-%012d", i)
}

func (db queueDB) insert(t *testing.T, ordinal int, projectID, categoryID, reporter, status, visibility, created, updated string, sticky bool) {
	t.Helper()
	db.exec(t, `INSERT INTO issues (id, project_id,category_id,reporter_id,summary,description,steps,additional_information,
		status,resolution,visibility,created_at,updated_at,sticky)
		VALUES ($1,$2,$3,$4,$5,'Fixture description','Fixture steps','Fixture information',$6,'open',$7,$8,$9,$10)`,
		workspaceFixtureID(ordinal), projectID, categoryID, reporter, fmt.Sprintf("Queue issue %d", ordinal),
		status, visibility, created, updated, sticky)
}

var workspaceRowID = regexp.MustCompile(`data-issue-id="([^"]+)"`)

func queueRowIDs(body string) []string {
	matches := workspaceRowID.FindAllStringSubmatch(body, -1)
	ids := make([]string, len(matches))
	for i, match := range matches {
		ids[i] = match[1]
	}
	return ids
}

func expectQueueIDs(t *testing.T, body string, want ...string) {
	t.Helper()
	if got := queueRowIDs(body); !slices.Equal(got, want) {
		t.Fatalf("queue row IDs = %v, want %v", got, want)
	}
}

// SR-328-0 criterion 7e66160f-c12a-5da5-9b1e-cce445ab75d9; TestCase f390ab2c-5221-4350-8704-acc3612d5ef5.
func TestWorkspacePostgresAuthorizedPageAndSnapshot(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	db.insert(t, 1, pilotProject, pilotCategory, firstActor, "new", "public", "2024-01-02", "2024-01-01", false)
	db.insert(t, 2, pilotProject, pilotCategory, firstActor, "in-progress", "public", "2024-01-02", "2024-01-03", false)
	db.insert(t, 3, pilotProject, pilotCategory, firstActor, "resolved", "private", "2024-01-01", "2024-01-02", true)
	db.insert(t, 4, pilotProject, pilotCategory, secondActor, "new", "private", "2024-05-01", "2024-05-01", true)
	db.insert(t, 5, publicProject, foreignCategory, firstActor, "new", "public", "2024-01-01", "2024-01-01", false)
	db.insert(t, 6, otherPrivate, pilotCategory, secondActor, "new", "public", "2024-01-03", "2024-01-03", false)
	db.exec(t, `INSERT INTO reporting_queue_settings (actor_id, project_id, columns, sticky_enabled, refresh_minutes)
		VALUES ($1,$2,ARRAY['id','summary','id','unsupported'],true,10)`, firstActor, pilotProject)

	scope := workspacePath + "?project=" + pilotProject
	original := db.access.Project
	wrote := false
	db.access.Project = func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
		project, err := original(ctx, tx, actor, scope)
		if !wrote && err == nil {
			wrote = true
			db.insert(t, 7, pilotProject, pilotCategory, firstActor, "new", "public", "2024-03-01", "2024-03-01", false)
		}
		return project, err
	}
	db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, db.access, nil))
	before := visit(db.server, http.MethodGet, scope, "", db.session, nil)
	expectResponse(t, before, 200, "")
	expectQueueIDs(t, before.Body.String(), workspaceFixtureID(3), workspaceFixtureID(2), workspaceFixtureID(1))
	expectWorkspaceText(t, before.Body.String(), `id="count-new">1<`)
	expectWorkspaceText(t, before.Body.String(), `id="count-in-progress">1<`)
	expectWorkspaceText(t, before.Body.String(), `id="count-resolved">1<`)
	expectWorkspaceText(t, before.Body.String(), `<th scope="col">ID</th><th scope="col">Summary</th>`)
	expectWorkspaceText(t, before.Body.String(), `content="600;url=/workspace?project=`+pilotProject)
	after := visit(db.server, http.MethodGet, scope, "", db.session, nil)
	expectQueueIDs(t, after.Body.String(), workspaceFixtureID(3), workspaceFixtureID(7), workspaceFixtureID(2), workspaceFixtureID(1))
	expectWorkspaceText(t, after.Body.String(), `id="count-new">2<`)
	other := visit(db.server, http.MethodGet, workspacePath, "", db.otherSession, nil)
	expectQueueIDs(t, other.Body.String(), workspaceFixtureID(6), workspaceFixtureID(5))
	notFound := visit(db.server, http.MethodGet, scope+"&issue="+workspaceFixtureID(5), "", db.session, nil)
	expectWorkspaceText(t, notFound.Body.String(), "Issue unavailable.")
	expectQueueIDs(t, notFound.Body.String(), workspaceFixtureID(3), workspaceFixtureID(7), workspaceFixtureID(2), workspaceFixtureID(1))
	repo := reportingpostgres.NewQueue(db.pool, db.access, fixtureLegacyQueue{})
	db.server.AttachQueue(repo)
	compat := visit(db.server, http.MethodGet, scope+"&view=working&page=99", "", db.session, nil)
	expectResponse(t, compat, 200, "")
	expectQueueIDs(t, compat.Body.String(), workspaceFixtureID(2), workspaceFixtureID(1))
	expectWorkspaceText(t, compat.Body.String(), `id="count-new">2<`)
	expectWorkspaceText(t, compat.Body.String(), `view=working`)
	db.exec(t, "UPDATE reporting_queue_settings SET sticky_enabled=false, refresh_minutes=0")
	ordinary := visit(db.server, http.MethodGet, scope, "", db.session, nil)
	expectQueueIDs(t, ordinary.Body.String(), workspaceFixtureID(7), workspaceFixtureID(2), workspaceFixtureID(1), workspaceFixtureID(3))
	compat = visit(db.server, http.MethodGet, scope+"&view=working", "", db.session, nil)
	expectQueueIDs(t, compat.Body.String(), workspaceFixtureID(7), workspaceFixtureID(2))
	if strings.Contains(compat.Body.String(), `http-equiv="refresh"`) {
		t.Fatal("zero refresh rendered a redirect")
	}
	refused := visit(db.server, http.MethodGet, scope+"&view=temporary&filter=x&page=%ZZ", "", db.otherSession, nil)
	if refused.Code != 404 || refused.Body.String() != "Project unavailable.\n" {
		t.Fatalf("project refusal after filter/page: %d %q", refused.Code, refused.Body.String())
	}
}

type fixtureLegacyQueue struct{}

func (fixtureLegacyQueue) Filter(_ context.Context, _ pgx.Tx, _ reporting.Request, _ int) (reportingpostgres.QueueFilter, error) {
	return reportingpostgres.QueueFilter{Limit: 2}, nil
}

// SR-328-0 criterion 7e66160f-c12a-5da5-9b1e-cce445ab75d9; TestCase f390ab2c-5221-4350-8704-acc3612d5ef5.
func TestWorkspacePostgresLargePageAndRedirectRank(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	db.exec(t, `INSERT INTO issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,
		status,resolution,visibility,created_at)
		SELECT ('94000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid,$1,$2,$3,'Fixture issue '||i,'Description','','',
			'new','open','public',TIMESTAMPTZ '2022-01-01' + i * INTERVAL '1 second'
		FROM generate_series(1,20001) issue(i)`, pilotProject, pilotCategory, firstActor)
	path := workspacePath + "?project=" + pilotProject
	penultimate := visit(db.server, http.MethodGet, path+"&page=1000", "", db.session, nil)
	expectResponse(t, penultimate, 200, "")
	if ids := queueRowIDs(penultimate.Body.String()); len(ids) != 20 || ids[0] != workspaceFixtureID(21) || ids[19] != workspaceFixtureID(2) {
		t.Fatalf("page 1000 = %v", ids)
	}
	expectWorkspaceText(t, penultimate.Body.String(), `rel="next" href="/workspace?page=1001&amp;project=`)
	final := visit(db.server, http.MethodGet, path+"&page=1001", "", db.session, nil)
	expectQueueIDs(t, final.Body.String(), workspaceFixtureID(1))
	expectWorkspaceText(t, final.Body.String(), `rel="prev" href="/workspace?page=1000&amp;project=`)
	if strings.Contains(final.Body.String(), `rel="next"`) {
		t.Fatal("last page has a Next link")
	}
	past := visit(db.server, http.MethodGet, path+"&page=9223372036854775807", "", db.session, nil)
	expectQueueIDs(t, past.Body.String())
	expectWorkspaceText(t, past.Body.String(), `id="count-new">20001<`)
	expectWorkspaceText(t, past.Body.String(), `rel="prev" href="/workspace?page=1001&amp;project=`)
	selected := visit(db.server, http.MethodGet, path+"&issue="+workspaceFixtureID(1), "", db.session, nil)
	expectQueueIDs(t, selected.Body.String(), workspaceFixtureID(1))
	expectWorkspaceText(t, selected.Body.String(), `<h2>Fixture issue 1</h2>`)
	explicit := visit(db.server, http.MethodGet, path+"&page=1&issue="+workspaceFixtureID(1), "", db.session, nil)
	ids := queueRowIDs(explicit.Body.String())
	if len(ids) != 20 || ids[0] != workspaceFixtureID(20001) {
		t.Fatalf("explicit page did not override inspector rank: %v", ids)
	}
	expectWorkspaceText(t, explicit.Body.String(), `<h2>Fixture issue 1</h2>`)
}

type revokingProjectReader struct {
	projects.Reader
	revoke func()
}

func (r revokingProjectReader) Lookup(ctx context.Context, actor, projectID string) (projects.Project, error) {
	project, err := r.Reader.Lookup(ctx, actor, projectID)
	if err == nil {
		r.revoke()
	}
	return project, err
}

// SR-328-0 criterion 7e66160f-c12a-5da5-9b1e-cce445ab75d9; TestCase f390ab2c-5221-4350-8704-acc3612d5ef5.
func TestWorkspacePostgresReauthorizesSelectedProject(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	db.insert(t, 1, pilotProject, pilotCategory, firstActor, "new", "private", "2024-01-02", "2024-01-01", true)
	db.server.AttachProjects(revokingProjectReader{db.server.projects, func() {
		db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	}})
	got := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject, "", db.session, nil)
	if got.Code != 404 || got.Body.String() != "Project unavailable.\n" || len(got.Result().Cookies()) != 0 {
		t.Fatalf("revoked selected scope leaked a response: HTTP %d %q cookies=%v", got.Code, got.Body.String(), got.Result().Cookies())
	}
}

// SR-328-0 criterion 7e66160f-c12a-5da5-9b1e-cce445ab75d9; TestCase f390ab2c-5221-4350-8704-acc3612d5ef5.
func TestWorkspacePostgresReporterListLimitPreservesDirectIssueRead(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_issue_read_policies
		(project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($1,10,55,26,'legacy_reporter')`, pilotProject)
	db.insert(t, 1, pilotProject, pilotCategory, firstActor, "new", "public", "2024-01-02", "2024-01-01", false)
	db.insert(t, 2, pilotProject, pilotCategory, secondActor, "resolved", "public", "2024-01-02", "2024-01-01", false)
	db.insert(t, 3, pilotProject, pilotCategory, secondActor, "new", "private", "2024-01-02", "2024-01-01", false)
	db.exec(t, "UPDATE issues SET assignee_id=$1 WHERE id IN ($2,$3)", firstActor, workspaceFixtureID(2), workspaceFixtureID(3))
	path := workspacePath + "?project=" + pilotProject
	list := visit(db.server, http.MethodGet, path, "", db.session, nil)
	expectQueueIDs(t, list.Body.String(), workspaceFixtureID(1))
	expectWorkspaceText(t, list.Body.String(), `id="count-new">1<`)
	expectWorkspaceText(t, list.Body.String(), `id="count-resolved">0<`)
	open := visit(db.server, http.MethodGet, path+"&issue="+workspaceFixtureID(2), "", db.session, func(r *http.Request) {
		r.AddCookie(list.Result().Cookies()[0])
	})
	expectQueueIDs(t, open.Body.String(), workspaceFixtureID(1))
	expectWorkspaceText(t, open.Body.String(), "<h2>Queue issue 2</h2>")
	if strings.Contains(open.Body.String(), ">Previous issue<") || strings.Contains(open.Body.String(), ">Next issue<") {
		t.Fatal("issue outside the narrower queue got adjacency")
	}
	private := visit(db.server, http.MethodGet, path+"&issue="+workspaceFixtureID(3), "", db.session, nil)
	expectWorkspaceText(t, private.Body.String(), "Issue unavailable.")
}

// For SR-328-0 an actual PostgreSQL read failure must suppress all fragments.
func TestWorkspacePostgresReadFailure(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	db.insert(t, 1, pilotProject, pilotCategory, firstActor, "new", "public", "2024-01-02", "2024-01-01", false)
	db.exec(t, "REVOKE SELECT ON reporting_queue_settings FROM "+db.role)
	got := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject, "", db.session, nil)
	if got.Code != 500 || got.Body.String() != "Workspace unavailable.\n" || len(got.Result().Cookies()) != 0 {
		t.Fatalf("read failure leaked stored state: got %d %q", got.Code, got.Body.String())
	}
}
