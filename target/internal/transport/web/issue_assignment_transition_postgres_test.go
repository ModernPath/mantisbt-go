package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase d0a1c424-ce3e-438f-a287-2fdeed534725.
func TestIssueFirstAssignmentAppliesCurrentWorkflowAndKeepsProjectionsAligned(t *testing.T) {
	db := openFilterDB(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision,updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, secondActor)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})

	compatibilityPaths := make(map[int]string)
	projected := func(t *testing.T, issueID, ordinary string, legacy int, want bool) {
		t.Helper()
		ordinaryPath := workspacePath + "?" + db.scope + "&status=" + ordinary
		location, exists := compatibilityPaths[legacy]
		if !exists {
			location = db.search(t, db.session, "", fmt.Sprintf("&status%%5B%%5D=%d", legacy))
			compatibilityPaths[legacy] = location
		}
		for _, path := range []string{ordinaryPath, location} {
			got := visit(db.server, http.MethodGet, path, "", db.session, nil)
			if ids := queueRowIDs(got.Body.String()); got.Code != 200 || slices.Contains(ids, issueID) != want {
				t.Fatalf("issue %s, path %s: returned %d and %v, want membership %t", issueID, path, got.Code, ids, want)
			}
		}
	}
	assertStored := func(t *testing.T, id, key string, code *int, wantHandler string, wantRevision int64) {
		t.Helper()
		var workspaceStatus, handler string
		var legacyStatus *int
		var revision int64
		err := db.admin.QueryRow(t.Context(), `SELECT status,legacy_status,COALESCE(assignee_id,''),write_revision
			FROM issues WHERE id=$1`, id).Scan(&workspaceStatus, &legacyStatus, &handler, &revision)
		if err != nil || workspaceStatus != key || (legacyStatus == nil) != (code == nil) ||
			(code != nil && legacyStatus != nil && *legacyStatus != *code) || handler != wantHandler || revision != wantRevision {
			t.Fatalf("issue %s: stored status=%q numeric=%v handler=%q revision=%d, err=%v",
				id, workspaceStatus, legacyStatus, handler, revision, err)
		}
		detail, err := reader.ReadIssue(t.Context(), firstActor, id)
		if err != nil || detail.Status != key || detail.Edit == nil || detail.Edit.Assignee != wantHandler || detail.Edit.Revision != wantRevision {
			t.Fatalf("issue %s: Inspector status=%q edit=%+v, err=%v", id, detail.Status, detail.Edit, err)
		}
	}
	assertAudit := func(t *testing.T, issueID, fields string, started time.Time) {
		t.Helper()
		var actor, eventActor, eventType string
		var revision int64
		var at, eventAt, issueAt time.Time
		var exactFields bool
		var protected, events int
		err := db.admin.QueryRow(t.Context(), `SELECT change.actor_id,change.revision,change.occurred_at,
			i.updated_at,history.actor_id,history.event_type,history.created_at,
			(SELECT jsonb_object_agg(f.field_key,jsonb_build_array(f.previous_value,f.edited_value))
			 FROM issue_change_fields f WHERE f.change_id=change.id)=$2::jsonb,
			(SELECT count(*) FROM issue_changes all_changes WHERE all_changes.issue_id=i.id),
			(SELECT count(*) FROM issue_history all_events WHERE all_events.issue_id=i.id)
			FROM issues i JOIN issue_changes change ON change.issue_id=i.id
			JOIN issue_history history ON history.issue_id=i.id WHERE i.id=$1`, issueID, fields).
			Scan(&actor, &revision, &at, &issueAt, &eventActor, &eventType, &eventAt, &exactFields, &protected, &events)
		if err != nil || !exactFields || revision != 2 || actor != firstActor || eventActor != firstActor ||
			eventType != "issue_edited" || at.Before(started) || !at.Equal(issueAt) || !at.Equal(eventAt) ||
			protected != 1 || events != 1 {
			t.Fatalf("issue %s: audit actor=%q rev=%d at=%s activity=%q/%q/%s exact=%t changes=%d events=%d err=%v",
				issueID, actor, revision, at, eventActor, eventType, eventAt, exactFields, protected, events, err)
		}
		detail, err := reader.ReadIssue(t.Context(), firstActor, issueID)
		if err != nil || len(detail.History) != 1 {
			t.Fatalf("issue %s: ordinary history = %+v, %v", issueID, detail.History, err)
		}
		if activity := detail.History[0]; activity.Type != "issue_edited" || activity.Actor != "reporter" ||
			activity.OccurredAt == nil || !activity.OccurredAt.Equal(at) || activity.NoteID != "" {
			t.Fatalf("issue %s: ordinary activity = %+v", issueID, activity)
		}
	}
	change := func(t *testing.T, id, oldHandler string, draft issues.IssueEditDraft) (time.Time, string) {
		t.Helper()
		var started time.Time
		if err := db.admin.QueryRow(t.Context(), "SELECT clock_timestamp()").Scan(&started); err != nil {
			t.Fatal(err)
		}
		handler := secondActor
		draft.IssueID, draft.Revision, draft.Assignee = id, 1, &handler
		result, err := reader.EditIssue(t.Context(), firstActor, draft)
		if err != nil || result.ProjectID != pilotProject || result.Revision != 2 {
			t.Fatalf("issue %s: first assignment from %q = %+v, %v", id, oldHandler, result, err)
		}
		return started, handler
	}

	fresh, imported := workspaceFixtureID(801), workspaceFixtureID(802)
	db.insert(t, 801, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.issue(t, 802, firstActor, "Imported incident", "", "", "", "new", "public")
	db.exec(t, "UPDATE issues SET legacy_status=10 WHERE id=$1", imported)
	t.Run("pinned defaults on fresh and imported issues", func(t *testing.T) {
		summary, priority := "Updated incident", 40
		tests := []struct {
			id, beforeTitle, afterTitle string
			draft                       issues.IssueEditDraft
		}{
			{fresh, "Queue issue 801", "Updated incident", issues.IssueEditDraft{Summary: &summary, Priority: &priority}},
			{imported, "Imported incident", "Imported incident", issues.IssueEditDraft{}},
		}
		assigned := 50
		for _, tc := range tests {
			projected(t, tc.id, "new", 10, true)
			projected(t, tc.id, "in-progress", 50, false)
			started, handler := change(t, tc.id, "", tc.draft)
			assertStored(t, tc.id, "in-progress", &assigned, handler, 2)
			fields := fmt.Sprintf(`{"assignee":[null,%q],"status":["new","in-progress"]}`, handler)
			if tc.draft.Summary != nil {
				fields = fmt.Sprintf(`{"assignee":[null,%q],"status":["new","in-progress"],"summary":[%q,%q],"priority":[30,40]}`, handler, tc.beforeTitle, tc.afterTitle)
			}
			assertAudit(t, tc.id, fields, started)
			projected(t, tc.id, "in-progress", 50, true)
			projected(t, tc.id, "new", 10, false)
		}
	})

	t.Run("effective policy and prior assignment", func(t *testing.T) {
		newStatus, assigned, resolved := 10, 50, 80
		for n, tc := range []struct {
			name, workflow string
			auto           bool
			target         int
			status         string
			statusCode     *int
			oldHandler     string
			advances       bool
		}{
			{"empty workflow", "{}", true, 50, "new", &newStatus, "", true},
			{"missing source edge", `{"20":[40]}`, true, 50, "new", &newStatus, "", true},
			{"explicit allowed edge", `{"10":[50]}`, true, 50, "new", &newStatus, "", true},
			{"explicit forbidden edge", `{"10":[20]}`, true, 50, "new", &newStatus, "", false},
			{"explicit empty edges", `{"10":[]}`, true, 50, "new", &newStatus, "", false},
			{"automatic assignment disabled", `{"10":[50]}`, false, 50, "new", &newStatus, "", false},
			{"assigned destination unmapped", "{}", true, 65, "new", &newStatus, "", false},
			{"already assigned status", "{}", true, 50, "in-progress", &assigned, "", false},
			{"status after Assigned", "{}", true, 50, "resolved", &resolved, "", false},
			{"reassignment", "{}", true, 50, "new", &newStatus, firstActor, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				configureAssignmentProjection(t, db, tc.auto, tc.target, tc.workflow)
				id, title := workspaceFixtureID(820+n), fmt.Sprintf("Assignment issue %d", 820+n)
				db.issue(t, 820+n, firstActor, title, "", "", "", tc.status, "public")
				db.exec(t, "UPDATE issues SET legacy_status=$2,assignee_id=NULLIF($3,'') WHERE id=$1", id, tc.statusCode, tc.oldHandler)
				projected(t, id, tc.status, *tc.statusCode, true)
				started, handler := change(t, id, tc.oldHandler, issues.IssueEditDraft{})
				if tc.advances {
					assertStored(t, id, "in-progress", &assigned, handler, 2)
					assertAudit(t, id, fmt.Sprintf(`{"assignee":[null,%q],"status":["new","in-progress"]}`, handler), started)
					projected(t, id, "in-progress", 50, true)
					projected(t, id, tc.status, *tc.statusCode, false)
					return
				}
				assertStored(t, id, tc.status, tc.statusCode, handler, 2)
				previous := "null"
				if tc.oldHandler != "" {
					previous = fmt.Sprintf("%q", tc.oldHandler)
				}
				assertAudit(t, id, fmt.Sprintf(`{"assignee":[%s,%q]}`, previous, handler), started)
				projected(t, id, tc.status, *tc.statusCode, true)
				if tc.status != "in-progress" {
					projected(t, id, "in-progress", 50, false)
				}
			})
		}
	})

	t.Run("refused assignment keeps status and audit unchanged", func(t *testing.T) {
		configureAssignmentProjection(t, db, true, 50, `{"10":[50]}`)
		id, title := workspaceFixtureID(860), "Unavailable handler incident"
		db.issue(t, 860, firstActor, title, "", "", "", "new", "public")
		db.exec(t, "UPDATE issues SET legacy_status=10 WHERE id=$1", id)
		projected(t, id, "new", 10, true)
		unavailable := "fixture-unavailable-actor"
		_, err := reader.EditIssue(t.Context(), firstActor, issues.IssueEditDraft{IssueID: id, Revision: 1, Assignee: &unavailable})
		if !errors.Is(err, issues.ErrIssueHandlerUnavailable) {
			t.Fatalf("assignment with unavailable candidate: %v", err)
		}
		newStatus := 10
		assertStored(t, id, "new", &newStatus, "", 1)
		detail, err := reader.ReadIssue(t.Context(), firstActor, id)
		if err != nil || len(detail.History) != 0 {
			t.Fatalf("refused assignment activity: %+v, %v", detail.History, err)
		}
		var changes int
		if err := db.admin.QueryRow(t.Context(), "SELECT count(*) FROM issue_changes WHERE issue_id=$1", id).Scan(&changes); err != nil || changes != 0 {
			t.Fatalf("protected audit after refused assignment: count=%d, err=%v", changes, err)
		}
		projected(t, id, "new", 10, true)
		projected(t, id, "in-progress", 50, false)
	})
}

func configureAssignmentProjection(t *testing.T, db filterDB, automatic bool, assigned int, workflow string) {
	t.Helper()
	db.exec(t, `INSERT INTO project_issue_write_policies(project_id,auto_assign,assigned_status,workflow)
		VALUES ($1,$2,$3,$4::jsonb)
		ON CONFLICT (project_id) DO UPDATE SET auto_assign=excluded.auto_assign,assigned_status=excluded.assigned_status,workflow=excluded.workflow`,
		pilotProject, automatic, assigned, workflow)
}
