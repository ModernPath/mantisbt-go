package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func noteFixture(t *testing.T) (queueDB, string) {
	t.Helper()
	db := openWorkspaceQueueDB(t)
	db.exec(t, "GRANT INSERT (issue_id, author_id, note, visibility, created_at) ON issue_notes TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_note_activity, issue_note_receipts TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, `UPDATE project_members SET role_level=25 WHERE actor_id=$1 AND project_id=$2`, firstActor, pilotProject)
	db.insert(t, 801, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.insert(t, 802, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachNoteCreation(reader); err != nil {
		t.Fatal(err)
	}
	return db, workspaceFixtureID(801)
}

func noteForm(t *testing.T, db queueDB, issue, body, visibility string) url.Values {
	t.Helper()
	form, err := db.server.noteCreate.form(firstActor, db.session, issue)
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{"note": {body}, "visibility": {visibility}, "form_token": {form.Token}, "submission_key": {form.SubmissionKey}}
}

func postNote(server *Server, path, body, session string, change func(*http.Request)) *httptest.ResponseRecorder {
	return visit(server, http.MethodPost, path, body, session, func(r *http.Request) {
		r.RequestURI = path
		if change != nil {
			change(r)
		}
	})
}

func noteState(t *testing.T, db queueDB, issue string) string {
	t.Helper()
	var digest string
	if err := db.admin.QueryRow(context.Background(), `SELECT jsonb_build_array(
		(SELECT updated_at FROM issues WHERE id=$1),
		(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM issue_notes n WHERE n.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_note_activity a WHERE a.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.actor_id,r.submission_key) FROM issue_note_receipts r WHERE r.issue_id=$1))::text`, issue).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	return digest
}

// Epic 945 criterion 76471298-e58e-593b-9245-cb1d6b78e31c; TestCase a6fd6d5f-9432-47a1-ac63-8a0773714149.
func TestNotesPostgresCreateRetryAndRollback(t *testing.T) {
	db, issue := noteFixture(t)
	path := issueDetailPath + issue + "/notes"
	location := "/workspace?issue=" + issue + "&project=" + pilotProject + "#issue-inspector"
	form := noteForm(t, db, issue, "  Public note  ", "public")
	start := noteState(t, db, issue)
	for _, tc := range []struct {
		name, path, body, session string
		modify                    func(*http.Request)
		status                    int
	}{
		{"session", path, form.Encode(), "", nil, 401},
		{"missing origin", path, form.Encode(), db.session, func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"foreign origin", path, form.Encode(), db.session, func(r *http.Request) { r.Header.Set("Origin", "https://different.test") }, 403},
		{"missing proof", path, "note=Example&visibility=public", db.session, nil, 403},
		{"malformed body", path, "note=%ZZ&visibility=public", db.session, nil, 400},
		{"duplicate field", path, form.Encode() + "&submission_key=dup", db.session, nil, 400},
		{"claimed author", path, form.Encode() + "&author_id=somebody", db.session, nil, 400},
		{"unsupported media", path, form.Encode(), db.session, func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }, 415},
		{"wrong issue proof", issueDetailPath + workspaceFixtureID(802) + "/notes", form.Encode(), db.session, nil, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectResponse(t, postNote(db.server, tc.path, tc.body, tc.session, tc.modify), tc.status, "")
		})
	}
	if got := noteState(t, db, issue); got != start {
		t.Fatal("transport refusals changed note state")
	}

	db.exec(t, `CREATE FUNCTION refuse_fixture_note_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture_activity_failure'; END; $$;
		CREATE TRIGGER refuse_note_activity BEFORE INSERT ON issue_note_activity
		FOR EACH ROW EXECUTE FUNCTION refuse_fixture_note_activity()`)
	failed := postNote(db.server, path, form.Encode(), db.session, nil)
	expectResponse(t, failed, 500, "")
	if !strings.Contains(failed.Body.String(), "note_create_failed") || strings.Contains(failed.Body.String(), "fixture_activity_failure") || noteState(t, db, issue) != start {
		t.Fatal("activity failure disclosed internals or left partial writes")
	}
	db.exec(t, "DROP TRIGGER refuse_note_activity ON issue_note_activity")

	tx, err := db.admin.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(context.Background(), `SELECT id FROM issues WHERE id=$1 FOR UPDATE`, issue); err != nil {
		t.Fatal(err)
	}
	completed := make(chan *httptest.ResponseRecorder, 2)
	body := form.Encode()
	for range 2 {
		go func() { completed <- postNote(db.server, path, body, db.session, nil) }()
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		var waiting int
		if err := tx.QueryRow(context.Background(), `WITH fresh AS (SELECT pg_stat_clear_snapshot()) SELECT count(*) FROM fresh, pg_stat_activity
			WHERE application_name=$1 AND wait_event_type='Lock'`, db.schema).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected two concurrent requests blocked on the parent, found %d", waiting)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case response := <-completed:
			expectResponse(t, response, 303, location)
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent note submit did not complete")
		}
	}

	var notes, events, receipts int
	if err := db.admin.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM issue_notes), (SELECT count(*) FROM issue_note_activity),
		(SELECT count(*) FROM issue_note_receipts)`).Scan(&notes, &events, &receipts); err != nil || notes != 1 || events != 1 || receipts != 1 {
		t.Fatalf("concurrent retry stored notes/events/receipts = %d/%d/%d (%v)", notes, events, receipts, err)
	}
	committed := noteState(t, db, issue)
	form.Set("note", "Public note")
	db.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, issue)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 303, location)
	fresh := noteForm(t, db, issue, "Fresh request", "public")
	expectResponse(t, postNote(db.server, path, fresh.Encode(), db.session, nil), 403, "")
	form.Set("note", "Different body")
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 409, "")
	if got := noteState(t, db, issue); got != committed {
		t.Fatal("retry or read-only refusal altered issue timestamp, note, activity or receipt")
	}

	// A receipt whose linked note no longer passes the current visibility check
	// must give the unavailable response, including for a conflicting payload.
	db.exec(t, `UPDATE issue_notes SET author_id=$2,visibility='private' WHERE issue_id=$1`, issue, secondActor)
	hidden := noteState(t, db, issue)
	for _, body := range []string{"Public note", "Different body"} {
		form.Set("note", body)
		expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 404, "")
	}
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 404, "")
	if got := noteState(t, db, issue); got != hidden {
		t.Fatal("access revocation checks changed the fixture state")
	}
}

// Epic 945 criterion ab10e794-a211-5b89-a007-a94e90dd8112; TestCase 4efb20ce-2612-43c6-b6f8-89a5afb56457.
func TestNotesPostgresCreatePolicyAndLimits(t *testing.T) {
	db, issue := noteFixture(t)
	for _, column := range []struct{ name, value string }{
		{"legacy_note_id", "98204"}, {"source_instance, source_note_id", "'untrusted', 1"}, {"retired_at", "now()"},
	} {
		_, err := db.pool.Exec(context.Background(), `INSERT INTO issue_notes (issue_id, author_id, note, visibility,`+column.name+
			`) VALUES ($1,$2,'Should be refused','public',`+column.value+`)`, issue, firstActor)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "42501" {
			t.Fatalf("runtime INSERT of %s did not get a PostgreSQL permission refusal: %v", column.name, err)
		}
	}
	path := issueDetailPath + issue + "/notes"
	location := "/workspace?issue=" + issue + "&project=" + pilotProject + "#issue-inspector"
	inspector := visit(db.server, http.MethodGet, "/workspace?project="+pilotProject+"&issue="+issue, "", db.session, nil)
	if inspector.Code != http.StatusOK || !strings.Contains(inspector.Body.String(), `id="note-create-form"`) ||
		!strings.Contains(inspector.Body.String(), `<option value="public" selected>Public</option>`) {
		t.Fatalf("eligible Reporter Inspector did not render the public default (HTTP %d)", inspector.Code)
	}
	start := noteState(t, db, issue)
	for _, tc := range []struct{ body, visibility string }{
		{"\u2003\u00a0", "public"}, {string([]byte{0xff}), "public"}, {"line\x00bad", "public"},
		{strings.Repeat("🗒", 65536), "public"}, {"valid", ""}, {"valid", "unknown"},
	} {
		form := noteForm(t, db, issue, tc.body, tc.visibility)
		expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 422, "")
	}
	oversize := noteForm(t, db, issue, strings.Repeat("x", maxNoteFormBytes), "public")
	expectResponse(t, postNote(db.server, path, oversize.Encode(), db.session, nil), 413, "")
	db.exec(t, `INSERT INTO issue_note_policies (project_id,add_threshold,private_threshold) VALUES ($1,40,55)`, pilotProject)
	public := noteForm(t, db, issue, "Public note", "public")
	expectResponse(t, postNote(db.server, path, public.Encode(), db.session, nil), 403, "")
	db.exec(t, `UPDATE issue_note_policies SET add_threshold=25 WHERE project_id=$1`, pilotProject)
	private := noteForm(t, db, issue, "Private note", "private")
	expectResponse(t, postNote(db.server, path, private.Encode(), db.session, nil), 403, "")
	db.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, issue)
	expectResponse(t, postNote(db.server, path, public.Encode(), db.session, nil), 403, "")
	if got := noteState(t, db, issue); got != start {
		t.Fatal("invalid or unauthorized submissions changed note state")
	}

	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	boundary := strings.Repeat("🗒", 65535)
	private.Set("note", " \u2003"+boundary+"\n")
	expectResponse(t, postNote(db.server, path, private.Encode(), db.session, nil), 303, location)
	var saved, visibility, actor, attributedActor, event string
	var refreshed bool
	err := db.admin.QueryRow(context.Background(), `SELECT n.note,n.visibility,n.author_id,a.actor_id,a.event_type,
		i.updated_at=n.created_at AND n.created_at>'2025-01-15'::timestamptz
		FROM issue_notes n JOIN issue_note_activity a ON a.note_id=n.id AND a.issue_id=n.issue_id
		JOIN issues i ON i.id=n.issue_id WHERE n.issue_id=$1`, issue).Scan(&saved, &visibility, &actor, &attributedActor, &event, &refreshed)
	if err != nil || saved != boundary || visibility != "private" || actor != firstActor || attributedActor != firstActor || event != "note_added" || !refreshed {
		t.Fatalf("authorized Manager override failed to store bounded attributed note and update timestamp: %v", err)
	}
}
