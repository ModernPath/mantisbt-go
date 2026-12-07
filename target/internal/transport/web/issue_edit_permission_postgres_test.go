package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase 7e9c772c-4f47-421d-8191-8f13a609d352.
func TestWorkspaceIssueEditPostgresCurrentPermissionAndProof(t *testing.T) {
	db, issueID := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, secondActor)
	db.exec(t, `INSERT INTO project_issue_write_policies (project_id,update_threshold,assign_threshold)
		VALUES ($1,55,70)`, pilotProject)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueEditing(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	proof := db.server.issueEdit.sign
	patch := func(target, session, origin, token string, revision int, changes string) (int, string) {
		t.Helper()
		headers := http.Header{"Content-Type": {"application/json"}}
		if origin != "" {
			headers.Set("Origin", origin)
		}
		payload := fmt.Sprintf(`{"revision":%d,"form_token":%q,%s}`, revision, token, changes)
		code, _, body := send(http.MethodPatch, issueDetailPath+target, session, payload, headers)
		return code, body
	}
	expect := func(code int, body string, want int, payload string) {
		t.Helper()
		if code != want || body != payload {
			t.Fatalf("issue patch returned %d %q, want %d %q", code, body, want, payload)
		}
	}
	expectSaved := func(code int, body string, revision int) {
		t.Helper()
		var saved struct {
			Revision int
			Location string
		}
		location := "/workspace?issue=" + issueID + "&project=" + pilotProject + "#issue-inspector"
		if code != http.StatusOK || json.Unmarshal([]byte(body), &saved) != nil || saved.Revision != revision || saved.Location != location {
			t.Fatalf("issue patch returned %d %q, want revision %d at %q", code, body, revision, location)
		}
	}
	snapshot := func() string {
		t.Helper()
		var state string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY row.id) FROM issues row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY row.id) FROM issue_history row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY row.id) FROM issue_changes row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY row.change_id,row.field_key) FROM issue_change_fields row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY row.issue_id,row.field_key,row.version) FROM issue_field_revisions row))::text`).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	refused := func(target, session, origin, token string, revision int, changes string, want int, errorCode string) {
		t.Helper()
		before := snapshot()
		code, body := patch(target, session, origin, token, revision, changes)
		expect(code, body, want, fmt.Sprintf("{\"error\":%q}\n", errorCode))
		if snapshot() != before {
			t.Fatal("refusal changed the issue or its history")
		}
	}

	fields := `"summary":"Permitted field-only edit"`
	combined := fmt.Sprintf(`"summary":"Combined edit","assignee":%q`, secondActor)
	issueProof := proof(firstActor, db.session, issueID, 1)
	otherIssueID := workspaceFixtureID(802)
	refused(issueID, db.session, "", issueProof, 1, fields, 403, "invalid_origin")
	refused(issueID, db.session, "https://different-origin.invalid", issueProof, 1, fields, 403, "invalid_origin")
	refused(issueID, db.session, testOrigin, "", 1, fields, 403, "invalid_form_token")
	refused(issueID, db.session, testOrigin, "invalid", 1, fields, 403, "invalid_form_token")
	refused(issueID, db.otherSession, testOrigin, issueProof, 1, fields, 403, "invalid_form_token")
	refused(otherIssueID, db.session, testOrigin, issueProof, 1, fields, 403, "invalid_form_token")
	refused(issueID, db.session, testOrigin, issueProof, 2, fields, 403, "invalid_form_token")

	// Policy 55/70 allows actor one to edit fields but not to combine an assignment.
	refused(issueID, db.session, testOrigin, issueProof, 1, combined, 403, "issue_edit_forbidden")
	code, body := patch(issueID, db.session, testOrigin, issueProof, 1, fields)
	expectSaved(code, body, 2)
	detail, err := reader.ReadIssue(t.Context(), firstActor, issueID)
	if err != nil || detail.Summary != "Permitted field-only edit" || detail.Edit == nil || detail.Edit.Revision != 2 || detail.Edit.Assignee != "" {
		t.Fatalf("field-only edit did not persist at revision 2: %+v, %v", detail.Edit, err)
	}

	// The same sessions remain valid after current policy changes. Actor two may
	// assign but cannot edit fields, including when submitting both operations.
	db.exec(t, "UPDATE project_issue_write_policies SET update_threshold=70,assign_threshold=55 WHERE project_id=$1", pilotProject)
	assignerProof := proof(secondActor, db.otherSession, issueID, 2)
	refused(issueID, db.otherSession, testOrigin, assignerProof, 2, fields, 403, "issue_edit_forbidden")
	refused(issueID, db.otherSession, testOrigin, assignerProof, 2, combined, 403, "issue_edit_forbidden")
	code, body = patch(issueID, db.otherSession, testOrigin, assignerProof, 2, fmt.Sprintf(`"assignee":%q`, secondActor))
	expectSaved(code, body, 3)

	// With both permissions available, the current status alone can forbid edits.
	db.exec(t, "UPDATE project_issue_write_policies SET update_threshold=55 WHERE project_id=$1", pilotProject)
	issueProof = proof(firstActor, db.session, issueID, 3)
	db.exec(t, "UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1", issueID)
	refused(issueID, db.session, testOrigin, issueProof, 3, fields, 403, "issue_edit_forbidden")
	refused(issueID, db.session, testOrigin, issueProof, 3, combined, 403, "issue_edit_forbidden")
	db.exec(t, "UPDATE issues SET status='new',legacy_status=10 WHERE id=$1", issueID)
	combined = fmt.Sprintf(`"summary":"Combined edit","assignee":%q`, firstActor)
	code, body = patch(issueID, db.session, testOrigin, issueProof, 3, combined)
	expectSaved(code, body, 4)
	detail, err = reader.ReadIssue(t.Context(), firstActor, issueID)
	if err != nil || detail.Summary != "Combined edit" || detail.Edit == nil || detail.Edit.Revision != 4 || detail.Edit.Assignee != firstActor {
		t.Fatalf("combined edit did not persist at revision 4: %+v, %v", detail.Edit, err)
	}
	db.exec(t, `INSERT INTO project_issue_read_policies
		(project_id,read_threshold,private_threshold,limited_threshold,limited_mode) VALUES ($1,10,70,0,'none')`, pilotProject)
	db.exec(t, "UPDATE issues SET visibility='private',reporter_id=$2 WHERE id=$1", otherIssueID, secondActor)
	missing := workspaceFixtureID(999)
	refused(otherIssueID, db.session, testOrigin, proof(firstActor, db.session, otherIssueID, 1), 1, fields, 404, "issue_unavailable")
	refused(missing, db.session, testOrigin, proof(firstActor, db.session, missing, 1), 1, fields, 404, "issue_unavailable")

	// Use a form issued before membership withdrawal while its session remains active.
	issueProof = proof(firstActor, db.session, issueID, 4)
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	refused(issueID, db.session, testOrigin, issueProof, 4, combined, 404, "issue_unavailable")
}
