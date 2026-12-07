package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const oldEditNote = "94500000-0000-4000-8000-000000000003"
const datedEditNote = "94500000-0000-4000-8000-000000000005"

func editNoteFixture(t *testing.T) (queueDB, string) {
	t.Helper()
	issue := workspaceFixtureID(803)
	store := openReportingDBWithMigrationSetup(t, func(db *reportingDB, migration string) {
		if migration != "0007_issue_note_creation.sql" {
			return
		}
		db.exec(t, `INSERT INTO projects (id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility) VALUES
			($1,'Case intake',true,false,'triage','unresolved','private')`, pilotProject)
		db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25),($1,$3,55)`, pilotProject, firstActor, secondActor)
		db.exec(t, `INSERT INTO project_issue_read_policies
			(project_id,read_threshold,private_threshold,limited_threshold,limited_mode) VALUES ($1,10,55,0,'none')`, pilotProject)
		queueDB{reportingDB: db}.insert(t, 803, pilotProject, pilotCategory, firstActor, "new", "private", "2025-01-15", "2025-01-15", false)
		db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility) VALUES ($1,$2,$3,'before edit','public')`, oldEditNote, issue, firstActor)
	})
	store.exec(t, "GRANT INSERT ON issue_note_activity, issue_note_revisions TO "+store.role)
	store.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+store.role)
	store.exec(t, "GRANT UPDATE (note, version, edited_at) ON issue_notes TO "+store.role)
	store.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility,created_at)
		VALUES ($1,$2,$3,'known created date','public','2021-10-12 08:09:10+00')`, datedEditNote, issue, firstActor)
	server, session, otherSession := verifyProjectSessions(t)
	reader := issuepostgres.NewIssueReader(store.pool, projectpostgres.New(store.pool), app.IssueProfiles{Identity: server.sessions})
	if err := server.AttachNoteEditing(reader); err != nil {
		t.Fatal(err)
	}
	return queueDB{reportingDB: store, server: server, session: session, otherSession: otherSession}, issue
}

func getNoteEditor(server *Server, path, session string) *httptest.ResponseRecorder {
	return visit(server, http.MethodGet, path, "", session, func(r *http.Request) { r.RequestURI = path })
}

func noteEditForm(t *testing.T, db queueDB, path, session, body, version string) url.Values {
	t.Helper()
	response := getNoteEditor(db.server, path, session)
	expectResponse(t, response, http.StatusOK, "")
	hidden := func(field string) string {
		t.Helper()
		match := regexp.MustCompile(`name="` + field + `" value="([^"]+)"`).FindStringSubmatch(response.Body.String())
		if len(match) != 2 {
			t.Fatalf("edit form did not include %s", field)
		}
		return match[1]
	}
	if got := hidden("version"); got != version {
		t.Fatalf("editor version = %s, want %s", got, version)
	}
	return url.Values{"note": {body}, "version": {version}, "form_token": {hidden("form_token")}}
}

func protectedNoteEditState(t *testing.T, db queueDB, issue string) string {
	t.Helper()
	var revisions string
	if err := db.admin.QueryRow(context.Background(), `SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.note_id,r.version)::text,'[]')
		FROM issue_note_revisions r WHERE r.issue_id=$1`, issue).Scan(&revisions); err != nil {
		t.Fatal(err)
	}
	return noteState(t, db, issue) + revisions
}

// Epic 945 criterion e4c132f8-4065-5d1f-83a2-d368c7de2132; TestCase 256c3482-b2d4-4114-9c71-087f4d6915b2.
func TestNotesPostgresEditVersionAndRevision(t *testing.T) {
	db, issue := editNoteFixture(t)
	path := noteEditPath(issue, oldEditNote)
	location := noteEditReturn(pilotProject, issue)
	initial := protectedNoteEditState(t, db, issue)

	expectResponse(t, getNoteEditor(db.server, path, db.session), 403, "")
	db.exec(t, `INSERT INTO issue_note_policies (project_id,owner_edit_threshold,other_edit_threshold) VALUES ($1,25,70)`, pilotProject)
	expectResponse(t, getNoteEditor(db.server, path, db.otherSession), 403, "")
	form := noteEditForm(t, db, path, db.session, "  corrected text  ", "1")
	expectResponse(t, postNote(db.server, path, form.Encode(), db.otherSession, nil), 403, "")
	badProof := form.Encode() + "&claimed_editor=somebody"
	expectResponse(t, postNote(db.server, path, badProof, db.session, nil), 400, "")
	db.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, issue)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 403, "")
	db.exec(t, `UPDATE issues SET status='new' WHERE id=$1`, issue)
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 404, "")
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25)`, pilotProject, firstActor)
	if got := protectedNoteEditState(t, db, issue); got != initial {
		t.Fatal("an early refusal changed note, revision, activity or issue time")
	}

	var canRead, canChange, canDelete bool
	if err := db.pool.QueryRow(context.Background(), `SELECT has_table_privilege('issue_note_revisions','SELECT'),
		has_table_privilege('issue_note_revisions','UPDATE'), has_table_privilege('issue_note_revisions','DELETE')`).Scan(&canRead, &canChange, &canDelete); err != nil || canRead || canChange || canDelete {
		t.Fatalf("runtime revision privileges read=%v update=%v delete=%v: %v", canRead, canChange, canDelete, err)
	}
	for _, table := range []string{"issue_note_revisions", "issue_note_activity"} {
		db.exec(t, `CREATE OR REPLACE FUNCTION reject_note_edit_test() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'fixture_write_failure'; END; $$;
			CREATE TRIGGER reject_note_edit BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION reject_note_edit_test()`)
		response := postNote(db.server, path, form.Encode(), db.session, nil)
		expectResponse(t, response, 500, "")
		if strings.Contains(response.Body.String(), "fixture_write_failure") || protectedNoteEditState(t, db, issue) != initial {
			t.Fatalf("%s failure disclosed details or left partial writes", table)
		}
		db.exec(t, "DROP TRIGGER reject_note_edit ON "+table)
	}

	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 303, location)
	changed := protectedNoteEditState(t, db, issue)
	if changed == initial {
		t.Fatal("the successful edit did not change persisted state")
	}
	var valid bool
	if err := db.admin.QueryRow(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM issue_notes n JOIN issue_note_revisions r ON r.note_id=n.id AND r.version=n.version
		JOIN issue_note_activity a ON a.note_id=n.id AND a.created_at=r.created_at
		JOIN issues i ON i.id=n.issue_id
		WHERE n.id=$1 AND n.version=2 AND n.author_id=$2 AND n.created_at IS NULL AND n.note='corrected text'
		AND r.previous_body='before edit' AND r.body=n.note AND r.actor_id=$2
		AND a.actor_id=$2 AND a.event_type='note_edited' AND n.edited_at=r.created_at AND i.updated_at=n.edited_at)`,
		oldEditNote, firstActor).Scan(&valid); err != nil || !valid {
		t.Fatalf("changed edit did not preserve author/date or persist exact revision/activity, %v", err)
	}
	unchanged := noteEditForm(t, db, path, db.session, "  corrected text ", "2")
	expectResponse(t, postNote(db.server, path, unchanged.Encode(), db.session, nil), 303, location)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 409, "")
	if got := protectedNoteEditState(t, db, issue); got != changed {
		t.Fatal("identical or stale edit changed one of the persisted records")
	}

	db.exec(t, `UPDATE issue_note_policies SET other_edit_threshold=55 WHERE project_id=$1`, pilotProject)
	secondPath := noteEditPath(issue, datedEditNote)
	secondForm := noteEditForm(t, db, secondPath, db.otherSession, "different editor", "1")
	expectResponse(t, postNote(db.server, secondPath, secondForm.Encode(), db.otherSession, nil), 303, location)
	if err := db.admin.QueryRow(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM issue_notes n JOIN issue_note_revisions r ON r.note_id=n.id AND r.version=n.version
		WHERE n.id=$1 AND n.author_id=$2 AND n.created_at='2021-10-12 08:09:10+00'::timestamptz
		AND r.actor_id=$3 AND r.body='different editor')`, datedEditNote, firstActor, secondActor).Scan(&valid); err != nil || !valid {
		t.Fatalf("other-user edit changed original attribution or known creation time, %v", err)
	}

	competing := make(chan *httptest.ResponseRecorder, 2)
	for _, text := range []string{"concurrent edit A", "concurrent edit B"} {
		request := noteEditForm(t, db, path, db.session, text, "2")
		go func() { competing <- postNote(db.server, path, request.Encode(), db.session, nil) }()
	}
	outcomes := map[int]int{(<-competing).Code: 1}
	outcomes[(<-competing).Code]++
	if outcomes[303] != 1 || outcomes[409] != 1 {
		t.Fatalf("expected one successful edit and one version conflict, got %v", outcomes)
	}
	if err := db.admin.QueryRow(context.Background(), `SELECT EXISTS (
		SELECT 1 FROM issue_notes n
		WHERE n.id=$1 AND n.version=3 AND n.note IN ('concurrent edit A','concurrent edit B')
		AND (SELECT count(*) FROM issue_note_revisions WHERE note_id=n.id)=2
		AND (SELECT count(*) FROM issue_note_activity WHERE note_id=n.id AND event_type='note_edited')=2)`,
		oldEditNote).Scan(&valid); err != nil || !valid {
		t.Fatalf("the competing edit left an extra revision or event, %v", err)
	}
}
