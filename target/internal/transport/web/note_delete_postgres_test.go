package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func deletionState(t *testing.T, db filterDB, issue string) string {
	t.Helper()
	var state string
	if err := db.admin.QueryRow(context.Background(), `SELECT jsonb_build_array(
		(SELECT to_jsonb(i) FROM issues i WHERE i.id=$1),
		(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM issue_notes n WHERE n.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_note_activity a WHERE a.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.id) FROM issue_attachments f WHERE f.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.note_id,r.version) FROM issue_note_revisions r WHERE r.issue_id=$1))::text`, issue).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func noteDeleteFormValues(t *testing.T, db filterDB, path, session string) url.Values {
	t.Helper()
	response := getNoteEditor(db.server, path, session)
	expectResponse(t, response, http.StatusOK, "")
	fields := url.Values{"confirm": {"remove"}}
	for _, field := range []string{"version", "form_token"} {
		values := regexp.MustCompile(`name="` + field + `" value="([^"]+)"`).FindStringSubmatch(response.Body.String())
		if len(values) != 2 {
			t.Fatalf("confirmation did not include %s", field)
		}
		fields.Set(field, values[1])
	}
	return fields
}

// Epic 945 S5 criterion 9c8e87a6-4995-5f51-985d-4804ebfd9d11; TestCase 7abeb4a1-7fdb-4894-bade-806a461b7b65.
func TestNotesPostgresDeleteRollbackAndScope(t *testing.T) {
	db := openFilterDB(t)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachIssueRead(issues.NewReading(reader))
	db.server.AttachAttachmentReader(reader)
	if err := db.server.AttachNoteDeletion(reader); err != nil {
		t.Fatal(err)
	}
	db.exec(t, "GRANT INSERT ON issue_note_activity TO "+db.role)
	db.exec(t, "GRANT UPDATE (note, version, retired_at) ON issue_notes TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT DELETE ON issue_attachments TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25)", pilotProject, secondActor)
	db.issue(t, 831, firstActor, "Retirement scope", "", "", "", "new", "public")
	db.issue(t, 832, firstActor, "Wrong parent control", "", "", "", "new", "public")
	issue, otherIssue := workspaceFixtureID(831), workspaceFixtureID(832)
	note, sibling, numericOnly := workspaceFixtureID(833), workspaceFixtureID(834), workspaceFixtureID(835)
	file, siblingFile, issueFile := workspaceFixtureID(836), workspaceFixtureID(837), workspaceFixtureID(838)
	db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,legacy_note_id,note,visibility,version,source_instance,source_note_id)
		VALUES ($1,$2,$3,97811,'Unique body before retirement','public',2,'fixture-import',123),
		       ($4,$2,$5,NULL,'Sibling note body','public',1,NULL,NULL),
		       ($6,$7,$5,97812,'Numeric-only note','public',1,NULL,NULL)`,
		note, issue, firstActor, sibling, secondActor, numericOnly, otherIssue)
	db.exec(t, `INSERT INTO legacy_actor_aliases (legacy_actor_id,actor_id) VALUES (812,$1)`, firstActor)
	db.exec(t, `INSERT INTO issue_note_revisions (issue_id,note_id,version,actor_id,previous_body,body,created_at)
		VALUES ($1,$2,2,$3,'Protected original','Unique body before retirement',statement_timestamp())`, issue, note, firstActor)
	db.exec(t, `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,$3,$4,'removed.txt','text/plain',1,'r'::bytea),
		       ($5,$2,$6,$4,'sibling.txt','text/plain',1,'s'::bytea),
		       ($7,$2,NULL,$4,'issue.txt','text/plain',1,'i'::bytea)`, file, issue, note, firstActor, siblingFile, sibling, issueFile)
	path := noteDeletePath(issue, note)
	content := func(attachment, session string) (int, string) {
		target := issueDetailPath + issue + "/attachments/" + attachment + "/content"
		response := visit(db.server, http.MethodGet, target, "", session, func(r *http.Request) { r.RequestURI = target })
		return response.Code, response.Body.String()
	}
	search := func(t *testing.T, present bool) {
		t.Helper()
		var want []int
		if present {
			want = []int{831}
		}
		for _, query := range []struct{ text, fields string }{
			{"Unique body before retirement", ""}, {"97811", ""}, {"", "&note_user_id%5B%5D=812"},
		} {
			db.results(t, db.search(t, db.otherSession, query.text, query.fields), db.otherSession, want...)
		}
	}
	search(t, true)
	before := deletionState(t, db, issue)
	expectResponse(t, getNoteEditor(db.server, path, db.otherSession), 403, "")
	expectResponse(t, getNoteEditor(db.server, noteDeletePath(otherIssue, note), db.session), 404, "")
	form := noteDeleteFormValues(t, db, path, db.session)
	if got := deletionState(t, db, issue); got != before {
		t.Fatal("reading or refusing confirmation changed persisted state")
	}
	forged := form.Encode() + "&form_token=forged"
	expectResponse(t, postNote(db.server, path, forged, db.session, nil), 400, "")
	originalToken := form.Get("form_token")
	form.Set("form_token", "forged")
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 403, "")
	form.Set("form_token", originalToken)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.otherSession, nil), 403, "")
	if got := deletionState(t, db, issue); got != before {
		t.Fatal("an invalid confirmation changed persisted state")
	}
	db.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, issue)
	readOnly := deletionState(t, db, issue)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 403, "")
	if got := deletionState(t, db, issue); got != readOnly {
		t.Fatal("a read-only refusal changed persisted state")
	}
	db.exec(t, `UPDATE issues SET status='new' WHERE id=$1`, issue)
	before = deletionState(t, db, issue)
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 404, "")
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)`, pilotProject, firstActor)
	if got := deletionState(t, db, issue); got != before {
		t.Fatal("a refused deletion changed persisted state")
	}
	db.exec(t, `UPDATE issue_notes SET version=3 WHERE id=$1`, note)
	stale := deletionState(t, db, issue)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 409, "")
	if got := deletionState(t, db, issue); got != stale {
		t.Fatal("a stale deletion changed persisted state")
	}
	form = noteDeleteFormValues(t, db, path, db.session)
	db.exec(t, `CREATE FUNCTION refuse_delete_test() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'forced refusal'; END; $$`)
	for _, test := range []struct{ table, event string }{{"issue_attachments", "DELETE"}, {"issue_note_activity", "INSERT"}} {
		db.exec(t, "CREATE TRIGGER refuse_note_deletion BEFORE "+test.event+" ON "+test.table+" FOR EACH ROW EXECUTE FUNCTION refuse_delete_test()")
		expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 500, "")
		if got := deletionState(t, db, issue); got != stale {
			t.Fatalf("failed %s operation modified protected state", test.table)
		}
		if status, data := content(file, db.otherSession); status != 200 || data != "r" {
			t.Fatalf("failed %s operation changed the live download", test.table)
		}
		db.exec(t, "DROP TRIGGER refuse_note_deletion ON "+test.table)
	}
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 303, noteEditReturn(pilotProject, issue))
	search(t, false)
	after := deletionState(t, db, issue)
	expectResponse(t, postNote(db.server, path, form.Encode(), db.session, nil), 404, "")
	if got := deletionState(t, db, issue); got != after {
		t.Fatal("repeated deletion changed persisted state")
	}
	wantMissing, missingBody := content(workspaceFixtureID(839), db.otherSession)
	if status, body := content(file, db.otherSession); status != 404 || status != wantMissing || body != missingBody {
		t.Fatal("deleted download differs from a missing file")
	}
	for id, data := range map[string]string{siblingFile: "s", issueFile: "i"} {
		if status, body := content(id, db.otherSession); status != 200 || body != data {
			t.Fatalf("sibling or issue file %s was changed", id)
		}
	}

	for _, actor := range []struct {
		token   string
		visible bool
	}{{db.session, true}, {db.otherSession, false}} {
		response := getNoteEditor(db.server, issueDetailPath+issue, actor.token)
		expectResponse(t, response, 200, "")
		payload := response.Body.String()
		if strings.Contains(payload, "note_deleted") != actor.visible {
			t.Fatalf("deletion event visibility differs: want visible=%v", actor.visible)
		}
		for _, hidden := range []string{note, file, "Protected original", "Unique body before retirement", "removed.txt"} {
			if strings.Contains(payload, hidden) {
				t.Fatal("deletion event leaked a protected identity or prior payload")
			}
		}
		if actor.visible && !strings.Contains(payload, `"occurred_at":`) {
			t.Fatal("visible deletion event omitted its time")
		}
	}
	var retained, updated, fileGone bool
	if err := db.admin.QueryRow(context.Background(), `SELECT
		EXISTS(SELECT 1 FROM issue_notes n WHERE n.id=$1 AND n.note='' AND n.retired_at IS NOT NULL AND n.version=4
			AND n.author_id=$2 AND n.legacy_note_id=97811 AND n.source_instance='fixture-import' AND n.source_note_id=123),
		EXISTS(SELECT 1 FROM issues i WHERE i.id=$3 AND i.updated_at > '2025-01-15'),
		NOT EXISTS(SELECT 1 FROM issue_attachments WHERE id=$4)`, note, firstActor, issue, file).Scan(&retained, &updated, &fileGone); err != nil || !retained || !updated || !fileGone {
		t.Fatalf("incomplete retirement: tombstone=%v updated=%v file gone=%v error=%v", retained, updated, fileGone, err)
	}
	if !strings.Contains(after, "Protected original") {
		t.Fatal("deletion lost its protected prior revision")
	}

	// The guarded synthetic writer refuses retired identities before comparing
	// payload or inserting.
	db.exec(t, `UPDATE issue_notes SET note='',retired_at=clock_timestamp() WHERE id=$1`, numericOnly)
	for _, claim := range []struct {
		instance        string
		source, numeric int
		issue, body     string
	}{
		{"fixture-import", 123, 97811, issue, "Unique body before retirement"},
		{"fixture-import", 123, 97813, otherIssue, "conflicting body"},
		{"another-import", 224, 97812, issue, "attempt on numeric-only binding"},
	} {
		var outcome string
		err := db.admin.QueryRow(context.Background(), `WITH retired AS (
			SELECT id FROM issue_notes WHERE retired_at IS NOT NULL AND
				((source_instance=$1 AND source_note_id=$2) OR legacy_note_id=$3)
		), written AS (
			INSERT INTO issue_notes (issue_id,author_id,note,visibility,source_instance,source_note_id,legacy_note_id)
			SELECT $4::uuid,'fixture-importer',$5,'public',$1,$2,$3 WHERE NOT EXISTS (SELECT 1 FROM retired)
			RETURNING id
		) SELECT CASE WHEN EXISTS(SELECT 1 FROM retired) THEN 'retired note identity'
			WHEN EXISTS(SELECT 1 FROM written) THEN 'written' ELSE 'unexpected' END`,
			claim.instance, claim.source, claim.numeric, claim.issue, claim.body).Scan(&outcome)
		if err != nil || outcome != "retired note identity" {
			t.Fatalf("retired import result %q: %v", outcome, err)
		}
	}
	_, err := db.admin.Exec(context.Background(), `UPDATE issue_notes SET retired_at=NULL,note='resurrection' WHERE id=$1`, note)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "retired note identity") {
		t.Fatalf("retired tombstone could be rewritten: %v", err)
	}
	_, err = db.admin.Exec(context.Background(), `INSERT INTO issue_notes (issue_id,author_id,note,visibility,source_instance,source_note_id)
		VALUES ($1,$2,'conflicting raw write','public','fixture-import',123)`, otherIssue, secondActor)
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" || pgErr.ConstraintName != "issue_note_source_identity" {
		t.Fatalf("a competing raw insert bypassed the durable source key: %v", err)
	}
	if got := deletionState(t, db, issue); got != after {
		t.Fatal("a rejected import changed protected state")
	}

	t.Run("upgrade retains numeric-only aliases", func(t *testing.T) {
		upgraded := openReportingDBWithMigrationSetup(t, func(db *reportingDB, migration string) {
			if !strings.HasSuffix(migration, "_issue_note_retirement.sql") {
				return
			}
			db.exec(t, `INSERT INTO projects (id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility)
				VALUES ($1,'Retirement upgrade',true,true,'new','open','public')`, pilotProject)
			queueDB{reportingDB: db}.insert(t, 840, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
			db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,legacy_note_id,note,visibility)
				VALUES ($1,$2,$3,97814,'Old alias without a source','public')`, numericOnly, workspaceFixtureID(840), firstActor)
		})
		var intact bool
		err := upgraded.admin.QueryRow(context.Background(), `SELECT legacy_note_id=97814 AND
			source_instance IS NULL AND source_note_id IS NULL AND retired_at IS NULL
			AND note='Old alias without a source' FROM issue_notes WHERE id=$1`, numericOnly).Scan(&intact)
		if err != nil || !intact {
			t.Fatalf("retirement migration changed an old unqualified alias: intact=%v error=%v", intact, err)
		}
	})
}
