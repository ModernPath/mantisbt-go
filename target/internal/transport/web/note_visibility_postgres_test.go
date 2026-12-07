package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

const visibilityNoteID = "94500000-0000-4000-8000-000000000057"
const visibilityFileID = "94500000-0000-4000-8000-000000000058"
const visibilityNoteBody = "private note visibility fixture marker"
const visibilityFileBytes = "real linked file bytes\n"

func noteVisibilityForm(t *testing.T, db filterDB, path, session, visibility, version string) url.Values {
	t.Helper()
	response := getNoteEditor(db.server, path, session)
	expectResponse(t, response, http.StatusOK, "")
	field := func(name string) string {
		t.Helper()
		match := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(response.Body.String())
		if len(match) != 2 {
			t.Fatalf("visibility form lacks %s", name)
		}
		return match[1]
	}
	if got := field("version"); got != version {
		t.Fatalf("visibility form version = %s, want %s", got, version)
	}
	return url.Values{"visibility": {visibility}, "version": {version}, "form_token": {field("form_token")}}
}

// Epic 945 criterion 334a210a-9934-583d-a459-3e54a1c33aad; TestCase 2a1562a9-d5dc-437a-a2f8-9f428091f3ab.
func TestNotesPostgresVisibilitySnapshot(t *testing.T) {
	db := openFilterDB(t)
	issue := workspaceFixtureID(856)
	db.issue(t, 856, firstActor, "Visibility control", "", "", "", "new", "public")
	db.exec(t, `UPDATE project_members SET role_level=40 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25)`, pilotProject, secondActor)
	db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility,created_at,edited_at)
		VALUES ($1,$2,$3,$4,'private','2025-01-10','2025-01-12')`, visibilityNoteID, issue, firstActor, visibilityNoteBody)
	db.exec(t, `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,$3,$4,'linked.txt','text/plain',octet_length($5::bytea),$5)`, visibilityFileID, issue, visibilityNoteID, firstActor, []byte(visibilityFileBytes))
	db.exec(t, "GRANT UPDATE (visibility,version) ON issue_notes TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_note_activity TO "+db.role)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachAttachmentReader(reader)
	if err := db.server.AttachNoteVisibility(reader); err != nil {
		t.Fatal(err)
	}
	path := issueDetailPath + issue + "/notes/" + visibilityNoteID + "/visibility"
	file := issueDetailPath + issue + "/attachments/" + visibilityFileID + "/content"
	workspace := workspacePath + "?project=" + pilotProject + "&issue=" + issue
	download := func(session string, status int) {
		t.Helper()
		response := getNoteEditor(db.server, file, session)
		expectResponse(t, response, status, "")
		if status == 200 && response.Body.String() != visibilityFileBytes {
			t.Fatalf("download bytes = %q", response.Body.String())
		}
	}
	download(db.session, 200)
	download(db.otherSession, 404)
	publish := noteVisibilityForm(t, db, path, db.session, "public", "1")

	db.exec(t, `UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	expectResponse(t, postNote(db.server, path, publish.Encode(), db.session, nil), 403, "")
	db.exec(t, `UPDATE project_members SET role_level=40 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, issue)
	expectResponse(t, postNote(db.server, path, publish.Encode(), db.session, nil), 403, "")
	db.exec(t, `UPDATE issues SET status='new' WHERE id=$1`, issue)
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	expectResponse(t, postNote(db.server, path, publish.Encode(), db.session, nil), 404, "")
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,40)`, pilotProject, firstActor)

	var published bool
	original := db.access.Project
	db.access.Project = func(ctx context.Context, tx pgx.Tx, actor, scope string) (projects.Project, error) {
		project, err := original(ctx, tx, actor, scope)
		if err == nil && !published {
			published = true
			// The Inspector's first authorization query has taken its snapshot.
			// Commit the normal POST on another connection before it reads the note.
			expectResponse(t, postNote(db.server, path, publish.Encode(), db.session, nil), 303, noteEditReturn(pilotProject, issue))
		}
		return project, err
	}
	_, provider := app.PilotCompatibility(20, false)
	db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, db.access, provider))
	assertInspector := func(visible bool) {
		t.Helper()
		response := visit(db.server, http.MethodGet, workspace, "", db.otherSession, nil)
		expectResponse(t, response, 200, "")
		body := response.Body.String()
		if strings.Contains(body, visibilityNoteBody) != visible || strings.Contains(body, visibilityFileID) != visible ||
			strings.Contains(body, "note_visibility_changed") != visible {
			t.Fatalf("Inspector note, attachment and activity expected visible=%t; got %s", visible, body)
		}
	}
	assertInspector(false)
	if !published {
		t.Fatal("Inspector did not exercise the interleaved commit")
	}
	assertInspector(true)
	download(db.otherSession, 200)
	db.results(t, db.search(t, db.otherSession, visibilityNoteBody, ""), db.otherSession, 856)
	expectResponse(t, postNote(db.server, path, publish.Encode(), db.session, nil), 409, "")

	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, secondActor)
	db.exec(t, `INSERT INTO issue_note_policies (project_id,other_edit_threshold,visibility_threshold) VALUES ($1,70,40)`, pilotProject)
	expectResponse(t, getNoteEditor(db.server, path, db.otherSession), 403, "")
	db.exec(t, `UPDATE issue_note_policies SET other_edit_threshold=55, visibility_threshold=70 WHERE project_id=$1`, pilotProject)
	expectResponse(t, getNoteEditor(db.server, path, db.otherSession), 403, "")
	db.exec(t, `UPDATE issue_note_policies SET visibility_threshold=40 WHERE project_id=$1`, pilotProject)
	expectResponse(t, getNoteEditor(db.server, path, db.otherSession), 200, "")
	db.exec(t, `UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2`, pilotProject, secondActor)

	publicState := noteState(t, db.queueDB, issue)
	unchanged := noteVisibilityForm(t, db, path, db.session, "public", "2")
	expectResponse(t, postNote(db.server, path, unchanged.Encode(), db.session, nil), 303, noteEditReturn(pilotProject, issue))
	if got := noteState(t, db.queueDB, issue); got != publicState {
		t.Fatal("unchanged visibility modified the note or added activity")
	}
	db.exec(t, `CREATE FUNCTION refuse_visibility_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture_activity_failure'; END; $$;
		CREATE TRIGGER refuse_visibility_activity BEFORE INSERT ON issue_note_activity
		FOR EACH ROW EXECUTE FUNCTION refuse_visibility_activity()`)
	privatize := noteVisibilityForm(t, db, path, db.session, "private", "2")
	expectResponse(t, postNote(db.server, path, privatize.Encode(), db.session, nil), 500, "")
	if got := noteState(t, db.queueDB, issue); got != publicState {
		t.Fatal("failed activity left partial visibility writes")
	}
	download(db.otherSession, 200)
	db.results(t, db.search(t, db.otherSession, visibilityNoteBody, ""), db.otherSession, 856)
	db.exec(t, "DROP TRIGGER refuse_visibility_activity ON issue_note_activity")

	expectResponse(t, postNote(db.server, path, privatize.Encode(), db.session, nil), 303, noteEditReturn(pilotProject, issue))
	download(db.otherSession, 404)
	download(db.session, 200)
	db.results(t, db.search(t, db.otherSession, visibilityNoteBody, ""), db.otherSession)
	var valid bool
	if err := db.admin.QueryRow(t.Context(), `SELECT (SELECT version=3 AND visibility='private'
		AND created_at='2025-01-10' AND edited_at='2025-01-12' FROM issue_notes WHERE id=$1)
		AND (SELECT updated_at='2025-01-15' FROM issues WHERE id=$2)
		AND (SELECT count(*)=2 AND count(*) FILTER(WHERE event_type='note_visibility_changed' AND actor_id=$3)=2
			FROM issue_note_activity WHERE note_id=$1)`, visibilityNoteID, issue, firstActor).Scan(&valid); err != nil || !valid {
		t.Fatalf("visibility changed unrelated timestamps or wrote incorrect versions/activities: %v", err)
	}
}
