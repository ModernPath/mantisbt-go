package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// Epic 942 W3 writer-side proof. The separate Epic 947 protected reader still
// has to prove stable field/version lookups through its authorized route.
func TestWorkspaceIssueEditsSerializeProtectedTextAndMetadata(t *testing.T) {
	db, issueID := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision,updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, secondActor)
	prior := [3]string{" prior description\n", "\tprior steps ", " prior additional information "}
	db.exec(t, `UPDATE issues SET legacy_issue_id=801, description=$2, steps=$3, additional_information=$4
		WHERE id=$1`, issueID, prior[0], prior[1], prior[2])
	db.exec(t, `CREATE FUNCTION hold_protected_edit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(),'test','protected-edit'));
		RETURN NEW; END; $$;
		CREATE TRIGGER hold_protected_edit BEFORE UPDATE ON issues FOR EACH ROW EXECUTE FUNCTION hold_protected_edit()`)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueEditing(reader); err != nil {
		t.Fatal(err)
	}
	db.server.AttachIssueRead(issues.NewReading(reader))
	server := httptest.NewTLSServer(db.server)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	type response struct {
		status int
		body   string
		err    error
	}
	request := func(method, session, payload string) response {
		req, err := http.NewRequestWithContext(ctx, method, server.URL+issueDetailPath+issueID, strings.NewReader(payload))
		if err != nil {
			return response{err: err}
		}
		req.Host = testAuthority
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		out, err := server.Client().Do(req)
		if err != nil {
			return response{err: err}
		}
		defer out.Body.Close()
		body, err := io.ReadAll(out.Body)
		return response{status: out.StatusCode, body: string(body), err: err}
	}
	payload := func(actor, session, summary string, bodies [3]string, priority int) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{
			"revision": 1, "form_token": db.server.issueEdit.sign(actor, session, issueID, 1),
			"summary": summary, "description": bodies[0], "steps_to_reproduce": bodies[1],
			"additional_information": bodies[2], "priority": priority,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	edited := [3]string{" edited description\n", "\tedited steps ", " édité additional information "}
	first := payload(firstActor, db.session, "Winning summary", edited, 40)
	second := payload(secondActor, db.otherSession, "Losing summary", [3]string{"losing description", "losing steps", "losing extra"}, 50)
	gate, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `SELECT pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(),'test','protected-edit'))`); err != nil {
		t.Fatal(err)
	}
	winner, loser := make(chan response, 1), make(chan response, 1)
	go func() { winner <- request(http.MethodPatch, db.session, first) }()
	winnerPID := statusRaceWaiter(t, ctx, gate, db.schema, int32(db.admin.PgConn().PID()))
	go func() { loser <- request(http.MethodPatch, db.otherSession, second) }()
	statusRaceWaiter(t, ctx, gate, db.schema, winnerPID)
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-winner; got.err != nil || got.status != http.StatusOK || !strings.Contains(got.body, `"revision":2`) {
		t.Fatalf("first editor returned %+v", got)
	}
	if got := <-loser; got.err != nil || got.status != http.StatusConflict || got.body != "{\"error\":\"issue_edit_stale\"}\n" {
		t.Fatalf("second editor returned %+v", got)
	}

	expectedText := map[string][2]string{
		"description":            {prior[0], edited[0]},
		"steps_to_reproduce":     {prior[1], edited[1]},
		"additional_information": {prior[2], edited[2]},
	}
	expectedSource := [2]string{"earliest_available", "edit"}
	var committed, protectedChange, exactFields bool
	var changedAt time.Time
	err = db.admin.QueryRow(ctx, `SELECT i.summary='Winning summary' AND i.priority=40 AND i.write_revision=2
		AND i.description=$3 AND i.steps=$4 AND i.additional_information=$5,
		(SELECT count(*)=1 AND bool_and(revision=2 AND actor_id=$2 AND occurred_at=i.updated_at)
		 FROM issue_changes WHERE issue_id=i.id),
		(SELECT jsonb_object_agg(f.field_key,jsonb_build_array(f.previous_value,f.edited_value))
		 FROM issue_change_fields f JOIN issue_changes c ON c.id=f.change_id WHERE c.issue_id=i.id)
		   ='{"summary":["Queue issue 801","Winning summary"],"priority":[30,40]}'::jsonb,
		i.updated_at FROM issues i WHERE i.id=$1`, issueID, firstActor, edited[0], edited[1], edited[2]).
		Scan(&committed, &protectedChange, &exactFields, &changedAt)
	if err != nil || !committed || !protectedChange || !exactFields {
		t.Fatalf("won revision/changed fields invariant: issue=%t change=%t fields=%t err=%v", committed, protectedChange, exactFields, err)
	}
	rows, err := db.admin.Query(ctx, `SELECT field_key,version,body,provenance,actor_id,occurred_at
		FROM issue_field_revisions WHERE issue_id=$1 ORDER BY field_key,version`, issueID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var field, body, source string
		var version int
		var actor *string
		var when *time.Time
		if err := rows.Scan(&field, &version, &body, &source, &actor, &when); err != nil {
			t.Fatal(err)
		}
		expected, ok := expectedText[field]
		if !ok || version < 1 || version > 2 || body != expected[version-1] || source != expectedSource[version-1] {
			t.Fatalf("wrong retained field %s version %d: body=%q source=%q", field, version, body, source)
		}
		if (version == 1 && (actor != nil || when != nil)) ||
			(version == 2 && (actor == nil || *actor != firstActor || when == nil || !when.Equal(changedAt))) {
			t.Fatalf("incorrect provenance for field %s version %d", field, version)
		}
		seen++
	}
	if err := rows.Err(); err != nil || seen != 6 {
		t.Fatalf("protected field rows=%d err=%v", seen, err)
	}

	read := request(http.MethodGet, db.otherSession, "")
	var detail struct {
		History []map[string]string `json:"history"`
		Issue   string              `json:"id"`
	}
	if read.err != nil || read.status != http.StatusOK || json.Unmarshal([]byte(read.body), &detail) != nil ||
		detail.Issue != issueID || len(detail.History) != 1 {
		t.Fatalf("authorized ordinary issue detail returned %+v", read)
	}
	history := detail.History[0]
	when, err := time.Parse(time.RFC3339Nano, history["occurred_at"])
	if err != nil || len(history) != 3 || !when.Equal(changedAt) || history["actor"] != "reporter" || history["type"] != "issue_edited" {
		t.Fatalf("ordinary history must carry attribution and time only: %+v (%v)", history, err)
	}
}
