package web

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase 1427f671-8817-4525-aa40-1c87ada1d0fb.
func TestWorkspaceOrdinaryStatusUsesCurrentPolicy(t *testing.T) {
	db, _ := noteFixture(t)
	db.exec(t, "GRANT UPDATE (status,legacy_status,resolution,legacy_resolution,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) TO "+db.role)
	db.exec(t, "INSERT INTO project_issue_write_policies (project_id) VALUES ($1)", pilotProject)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	setPolicy := func(t *testing.T, role, readOnly int, workflow, lifecycle string) {
		t.Helper()
		db.exec(t, "UPDATE project_members SET role_level=$3 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor, role)
		db.exec(t, "UPDATE project_issue_write_policies SET readonly_status=$2,workflow=$3,lifecycle=$4 WHERE project_id=$1",
			pilotProject, readOnly, workflow, lifecycle)
	}
	snapshot := func(t *testing.T, id string) string {
		t.Helper()
		var state string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(to_jsonb(i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h WHERE h.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f
			 JOIN issue_changes c ON c.id=f.change_id WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e WHERE e.issue_id=i.id)
		)::text FROM issues i WHERE i.id=$1`, id).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	patch := func(t *testing.T, id string, revision int, fields string, want int) {
		t.Helper()
		before := snapshot(t, id)
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, id, int64(revision))}}
		body := fmt.Sprintf(`{"revision":%d,%s}`, revision, fields)
		status, _, payload := send(http.MethodPatch, issueDetailPath+id+"/status", db.session, body, headers)
		if status != want {
			t.Fatalf("status write %s = HTTP %d %q, want %d", body, status, payload, want)
		}
		if want != http.StatusOK && before != snapshot(t, id) {
			t.Fatalf("refused status write changed issue or audit: %s", body)
		}
	}
	options := func(t *testing.T, id string, want []int) {
		t.Helper()
		detail, err := reader.ReadIssue(t.Context(), firstActor, id)
		if err != nil {
			t.Fatal(err)
		}
		var actual []int
		if detail.Lifecycle != nil {
			for _, option := range detail.Lifecycle.Options {
				if option.Action != issues.ChangeStatus {
					t.Fatalf("ordinary source unexpectedly offered %q", option.Action)
				}
				actual = append(actual, option.Status)
			}
		}
		if !slices.Equal(actual, want) {
			t.Fatalf("ordinary status options %v, want %v", actual, want)
		}
	}

	for index, scenario := range []struct {
		name, source, workflow, lifecycle string
		role, readOnly, target, response  int
		choices                           []int
	}{
		{"reporter lacks ordinary access", "new", `{"10":[20]}`, "{}", 25, 80, 20, 403, nil},
		{"target threshold filters choices", "new", `{"10":[20,30]}`, `{"target_status_thresholds":{"20":70}}`, 55, 80, 20, 403, []int{30}},
		{"target threshold met", "new", `{"10":[20,30]}`, `{"target_status_thresholds":{"20":70}}`, 70, 80, 20, 200, []int{20, 30}},
		{"submit fallback uses report threshold", "feedback", `{"20":[10]}`, `{"report_threshold":70}`, 55, 80, 10, 403, nil},
		{"submit fallback threshold met", "feedback", `{"20":[10]}`, `{"report_threshold":70}`, 70, 80, 10, 200, []int{10}},
		{"absent source edge falls back", "new", `{"30":[]}`, "{}", 55, 80, 20, 200, []int{20, 30, 40, 50}},
		{"explicit edge forbids target", "new", `{"10":[30]}`, "{}", 55, 80, 20, 403, []int{30}},
		{"explicit empty edges", "new", `{"10":[]}`, "{}", 55, 80, 20, 403, nil},
		{"active source is read-only", "feedback", `{"20":[50]}`, "{}", 55, 20, 50, 403, nil},
		{"active source override is authorized", "feedback", `{"20":[50]}`, "{}", 70, 20, 50, 200, []int{50}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ordinal := 850 + index
			id := workspaceFixtureID(ordinal)
			db.insert(t, ordinal, pilotProject, pilotCategory, firstActor, scenario.source, "public", "2025-01-15", "2025-01-15", false)
			setPolicy(t, scenario.role, scenario.readOnly, scenario.workflow, scenario.lifecycle)
			options(t, id, scenario.choices)
			if scenario.role == 25 {
				patch(t, id, 1, `"action":"reopen","status":20`, 422)
			}
			patch(t, id, 1, fmt.Sprintf(`"action":"change_status","status":%d`, scenario.target), scenario.response)
			if scenario.response == http.StatusOK {
				var status, revision int
				err := db.admin.QueryRow(t.Context(), "SELECT legacy_status,write_revision FROM issues WHERE id=$1", id).
					Scan(&status, &revision)
				if err != nil || status != scenario.target || revision != 2 {
					t.Fatalf("ordinary status saved %d at revision %d, want %d at revision 2, err=%v",
						status, revision, scenario.target, err)
				}
			}
		})
	}

	active, closed := workspaceFixtureID(801), workspaceFixtureID(802)
	setPolicy(t, 55, 80, `{"10":[20],"20":[50],"80":[20]}`, "{}")
	options(t, active, []int{20})
	setPolicy(t, 55, 80, `{"10":[],"20":[50],"80":[20]}`, "{}")
	patch(t, active, 1, `"action":"change_status","status":20`, 403)
	setPolicy(t, 55, 80, `{"10":[20],"20":[50],"80":[20]}`, "{}")
	options(t, active, []int{20})
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	patch(t, active, 1, `"action":"change_status","status":20`, 404)

	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, firstActor)
	db.exec(t, "UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20 WHERE id=$1", closed)
	patch(t, closed, 1, `"action":"reopen","status":20`, 200)
	patch(t, closed, 2, `"action":"change_status","status":50,"resolution":30`, 422)
	patch(t, closed, 2, `"action":"change_status","status":50`, 200)
	var status, resolution, revision int
	err := db.admin.QueryRow(t.Context(), "SELECT legacy_status,legacy_resolution,write_revision FROM issues WHERE id=$1", closed).
		Scan(&status, &resolution, &revision)
	if err != nil || status != 50 || resolution != 30 || revision != 3 {
		t.Fatalf("ordinary transition after Reopen persisted %d/%d/%d, err=%v", status, resolution, revision, err)
	}
}
