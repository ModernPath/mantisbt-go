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

// TestCase a16b70df-8c42-4e35-9554-b902af790930.
func TestWorkspaceIssueAssignmentClearPreservesStatus(t *testing.T) {
	db, issueID := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "INSERT INTO project_issue_write_policies (project_id,update_threshold,assign_threshold) VALUES ($1,70,55)", pilotProject)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, secondActor)
	db.exec(t, "UPDATE issues SET status='feedback',legacy_status=20,assignee_id=$2 WHERE id=$1", issueID, secondActor)
	setRole := func(role int) {
		t.Helper()
		db.exec(t, "UPDATE project_members SET role_level=$3 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor, role)
	}
	setRole(70)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueEditing(reader); err != nil {
		t.Fatal(err)
	}

	type state struct {
		summary, status, assignee, updatedAt string
		legacyStatus, history, ownership     int
		revision                             int64
		unassigned                           bool
	}
	load := func() state {
		t.Helper()
		var current state
		err := db.admin.QueryRow(t.Context(), `SELECT i.summary,i.status,COALESCE(i.assignee_id,''),i.updated_at::text,
			i.legacy_status,i.write_revision,i.assignee_id IS NULL,
			(SELECT count(*) FROM issue_history h WHERE h.issue_id=i.id),
			(SELECT count(*) FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id
				WHERE c.issue_id=i.id AND f.field_key='assignee')
			FROM issues i WHERE i.id=$1`, issueID).
			Scan(&current.summary, &current.status, &current.assignee, &current.updatedAt,
				&current.legacyStatus, &current.revision, &current.unassigned, &current.history, &current.ownership)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	send := issueLifecycleHTTPS(t, db.server)
	patch := func(revision int64, fields string, want int, code string) int64 {
		t.Helper()
		proof := db.server.issueEdit.sign(firstActor, db.session, issueID, revision)
		payload := fmt.Sprintf(`{"revision":%d,"form_token":%q,%s}`, revision, proof, fields)
		status, _, body := send(http.MethodPatch, issueDetailPath+issueID, db.session, payload,
			http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}})
		if status != want || (code != "" && !strings.Contains(body, code)) {
			t.Fatalf("patch %s returned %d %q, want %d %q", fields, status, body, want, code)
		}
		if want != http.StatusOK {
			return 0
		}
		var response struct{ Revision int64 }
		if err := json.Unmarshal([]byte(body), &response); err != nil {
			t.Fatalf("decode patch response: %v", err)
		}
		return response.Revision
	}

	initial := load()
	revision := patch(initial.revision, `"summary":"Edited without a handler field"`, http.StatusOK, "")
	omitted := load()
	if revision != initial.revision+1 || omitted.revision != revision ||
		omitted.summary != "Edited without a handler field" || omitted.assignee != secondActor || omitted.unassigned ||
		omitted.status != initial.status || omitted.legacyStatus != initial.legacyStatus ||
		omitted.history != initial.history+1 || omitted.ownership != initial.ownership {
		t.Fatalf("omitting the handler changed ownership or status: before=%+v after=%+v", initial, omitted)
	}
	setRole(55)
	patch(revision, `"summary":"Disallowed ordinary edit"`, http.StatusForbidden, "issue_edit_forbidden")
	if got := patch(revision, fmt.Sprintf(`"assignee":%q`, secondActor), http.StatusOK, ""); got != revision || load() != omitted {
		t.Fatal("resubmitting the existing handler changed issue or history")
	}

	setRole(40)
	patch(revision, `"assignee":null`, http.StatusForbidden, "issue_edit_forbidden")
	if load() != omitted {
		t.Fatal("refusal below the assignment threshold changed stored state")
	}
	setRole(55)
	db.exec(t, "UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1", issueID)
	readOnly := load()
	patch(revision, `"assignee":null`, http.StatusForbidden, "issue_edit_forbidden")
	if load() != readOnly {
		t.Fatal("read-only refusal changed stored state")
	}
	db.exec(t, "UPDATE issues SET status='feedback',legacy_status=20 WHERE id=$1", issueID)
	patch(revision, `"status":"resolved","assignee":null`, http.StatusBadRequest, "invalid_issue_patch")
	if load() != omitted {
		t.Fatal("a patch with a caller-supplied status changed stored state")
	}

	newRevision := patch(revision, `"assignee":null`, http.StatusOK, "")
	cleared := load()
	if newRevision != revision+1 || cleared.revision != newRevision || !cleared.unassigned ||
		cleared.status != omitted.status || cleared.legacyStatus != omitted.legacyStatus ||
		cleared.summary != omitted.summary || cleared.history != omitted.history+1 ||
		cleared.ownership != omitted.ownership+1 {
		t.Fatalf("clearing ownership changed unrelated state: before=%+v after=%+v", omitted, cleared)
	}
	var actor, field, previous, edited string
	err := db.admin.QueryRow(t.Context(), `SELECT c.actor_id,f.field_key,f.previous_value::text,f.edited_value::text
		FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id
		WHERE c.issue_id=$1 AND c.revision=$2`, issueID, newRevision).Scan(&actor, &field, &previous, &edited)
	if err != nil || actor != firstActor || field != "assignee" || previous != fmt.Sprintf("%q", secondActor) || edited != "null" {
		t.Fatalf("clearing ownership audit = %q %q %s %s, error=%v", actor, field, previous, edited, err)
	}
	if got := patch(newRevision, `"assignee":null`, http.StatusOK, ""); got != newRevision || load() != cleared {
		t.Fatal("repeating the clear changed issue or history")
	}
}
