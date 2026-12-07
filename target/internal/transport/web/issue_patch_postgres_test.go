package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase 540fad03-e2bf-4343-a4ff-c6ecdf4e9e64.
func TestWorkspaceIssuePatchPostgresContract(t *testing.T) {
	db, issueID := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "UPDATE issues SET steps='Keep steps', additional_information='Keep additional', assignee_id=$2 WHERE id=$1", issueID, secondActor)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueEditing(reader); err != nil {
		t.Fatal(err)
	}

	send := issueLifecycleHTTPS(t, db.server)
	path := issueDetailPath + issueID
	patch := func(t *testing.T, body string, want int) string {
		t.Helper()
		status, _, payload := send(http.MethodPatch, path, db.session, body, http.Header{
			"Origin": {testOrigin}, "Content-Type": {"application/json"},
		})
		if status != want {
			t.Fatalf("issue patch returned %d %q, want %d", status, payload, want)
		}
		return payload
	}
	prefix := func(revision int64) string {
		proof := db.server.issueEdit.sign(firstActor, db.session, issueID, revision)
		return fmt.Sprintf(`{"revision":%d,"form_token":%q`, revision, proof)
	}
	snapshot := func(t *testing.T) string {
		t.Helper()
		var state string
		if err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			to_jsonb(i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h WHERE h.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.revision) FROM issue_changes c WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY c.revision, f.field_key)
				FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.field_key,r.version) FROM issue_field_revisions r WHERE r.issue_id=i.id)
		)::text FROM issues i WHERE i.id=$1`, issueID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	initial := snapshot(t)
	current := prefix(1)
	for _, invalid := range []struct {
		name, body string
		status     int
	}{
		{"empty body", "", http.StatusBadRequest},
		{"empty object", "{}", http.StatusBadRequest},
		{"no change fields", current + "}", http.StatusUnprocessableEntity},
		{"missing revision", `{"form_token":"unused","summary":"candidate"}`, http.StatusBadRequest},
		{"duplicate revision", current + `,"revision":1,"summary":"candidate"}`, http.StatusBadRequest},
		{"broken object", current + `,"summary":`, http.StatusBadRequest},
		{"multiple objects", current + `,"summary":"candidate"}{}`, http.StatusBadRequest},
		{"duplicate escaped field", current + `,"summary":"first","summ\u0061ry":"second"}`, http.StatusBadRequest},
		{"unsupported field", current + `,"summary":"candidate","status":"resolved"}`, http.StatusBadRequest},
		{"blank required text", current + `,"summary":" \t "}`, http.StatusUnprocessableEntity},
		{"unsupported priority", current + `,"priority":999}`, http.StatusUnprocessableEntity},
		{"oversized body", current + `,"summary":"` + strings.Repeat("x", maxIssuePatchBytes) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			patch(t, invalid.body, invalid.status)
			if snapshot(t) != initial {
				t.Fatal("refused edit changed the issue or its history")
			}
		})
	}

	readRevision := func(payload string, want int64) {
		t.Helper()
		var result struct{ Revision int64 }
		if err := json.Unmarshal([]byte(payload), &result); err != nil || result.Revision != want {
			t.Fatalf("issue patch returned revision %d, want %d, error %v", result.Revision, want, err)
		}
	}
	readRevision(patch(t, current+`,"summary":"Edit only the summary"}`, http.StatusOK), 2)
	var summary, description, steps, additional, assignee, status string
	var priority int
	var revision int64
	if err := db.admin.QueryRow(t.Context(), `SELECT summary, description, steps, additional_information,
		assignee_id, status, priority, write_revision FROM issues WHERE id=$1`, issueID).
		Scan(&summary, &description, &steps, &additional, &assignee, &status, &priority, &revision); err != nil {
		t.Fatal(err)
	}
	if summary != "Edit only the summary" || description != "Fixture description" || steps != "Keep steps" ||
		additional != "Keep additional" || assignee != secondActor || status != "new" || priority != 30 || revision != 2 {
		t.Fatalf("saved summary or omitted state changed: %q %q %q %q %q %q %d %d",
			summary, description, steps, additional, assignee, status, priority, revision)
	}
	saved := snapshot(t)
	patch(t, current+`,"summary":"Stale summary"}`, http.StatusConflict)
	readRevision(patch(t, prefix(2)+`,"summary":"Edit only the summary"}`, http.StatusOK), 2)
	if snapshot(t) != saved {
		t.Fatal("stale or unchanged edit altered the issue, timestamps, revision, or history")
	}
}
