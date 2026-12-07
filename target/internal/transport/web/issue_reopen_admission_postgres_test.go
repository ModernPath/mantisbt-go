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

// TestCase 3ee566c3-97ac-4f15-958a-9af1a542ba7b.
func TestWorkspaceIssueReopenPostgresCurrentAdmission(t *testing.T) {
	db, resolved := noteFixture(t)
	closed, active := workspaceFixtureID(802), workspaceFixtureID(803)
	db.insert(t, 803, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25)", pilotProject, secondActor)
	db.exec(t, "UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20 WHERE id=$1", resolved)
	db.exec(t, "UPDATE issues SET status='closed',legacy_status=90,resolution='fixed',legacy_resolution=20 WHERE id=$1", closed)
	db.exec(t, "UPDATE issues SET legacy_status=10,legacy_resolution=10 WHERE id=$1", active)
	db.exec(t, "GRANT UPDATE (status,legacy_status,resolution,legacy_resolution,write_revision,updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) TO "+db.role)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	patch := func(t *testing.T, id, session, action string, revision int64, extra string) (int, string) {
		t.Helper()
		actor, ok := db.server.sessions.Actor(session)
		if !ok {
			t.Fatal("fixture session is unavailable")
		}
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}}
		headers.Set(issueLifecycleProofHeader, db.server.issueLifecycle.proof(actor, session, id, revision))
		payload := fmt.Sprintf(`{"action":%q,"revision":%d%s}`, action, revision, extra)
		code, _, body := send(http.MethodPatch, issueDetailPath+id+"/status", session, payload, headers)
		return code, body
	}
	snapshot := func(t *testing.T, id string) string {
		t.Helper()
		var state string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(to_jsonb(i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h WHERE h.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f
			 JOIN issue_changes c ON c.id=f.change_id WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.field_key,r.version) FROM issue_field_revisions r WHERE r.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e WHERE e.issue_id=i.id))::text
			FROM issues i WHERE i.id=$1`, id).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	refused := func(t *testing.T, id, session, action string, revision int64, extra string, want int, payload string) {
		t.Helper()
		before := snapshot(t, id)
		code, body := patch(t, id, session, action, revision, extra)
		if expected := fmt.Sprintf("{\"error\":%q}\n", payload); code != want || body != expected {
			t.Fatalf("%s %s returned %d %q, want %d %q", id, action, code, body, want, expected)
		}
		if snapshot(t, id) != before {
			t.Fatalf("%s %s refusal wrote issue state or activity", id, action)
		}
	}
	saved := func(t *testing.T, id, session, action string, revision int64, extra, status, resolution string, wantStatus, wantResolution int) {
		t.Helper()
		code, body := patch(t, id, session, action, revision, extra)
		var result struct {
			ProjectID  string `json:"project_id"`
			Revision   int64  `json:"revision"`
			Status     int    `json:"status"`
			Resolution int    `json:"resolution"`
		}
		if code != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil || result.ProjectID != pilotProject ||
			result.Revision != revision+1 || result.Status != wantStatus || result.Resolution != wantResolution {
			t.Fatalf("%s %s returned %d %q; want revision %d with status %d and resolution %d", id, action, code, body, revision+1, wantStatus, wantResolution)
		}
		var matches bool
		err := db.admin.QueryRow(t.Context(), `SELECT status=$2 AND resolution=$3 AND legacy_status=$4
			AND legacy_resolution=$5 AND write_revision=$6 FROM issues WHERE id=$1`,
			id, status, resolution, wantStatus, wantResolution, revision+1).Scan(&matches)
		if err != nil || !matches {
			t.Fatalf("%s %s did not persist canonical and numeric state: matches=%t, err=%v", id, action, matches, err)
		}
	}
	policy := func(lifecycle, workflow string) {
		db.exec(t, `INSERT INTO project_issue_write_policies(project_id,lifecycle,workflow)
			VALUES ($1,$2::jsonb,$3::jsonb)
			ON CONFLICT (project_id) DO UPDATE SET lifecycle=excluded.lifecycle, workflow=excluded.workflow`, pilotProject, lifecycle, workflow)
	}

	t.Run("default classification and reporter exception", func(t *testing.T) {
		refused(t, active, db.session, "reopen", 1, `,"status":20`, 422, "invalid_lifecycle_action")
		refused(t, resolved, db.otherSession, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		refused(t, resolved, db.session, "reopen", 1, `,"status":30`, 422, "invalid_lifecycle_action")
		policy(`{"allow_reporter_reopen":false}`, "{}")
		refused(t, resolved, db.session, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		policy(`{"report_threshold":40}`, "{}")
		refused(t, resolved, db.session, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		policy("{}", `{"80":[]}`)
		refused(t, resolved, db.session, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		policy("{}", `{"80":[20],"20":[50]}`)

		db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, secondActor)
		refused(t, resolved, db.otherSession, "change_status", 1, `,"status":20`, 422, "invalid_lifecycle_action")
		refused(t, resolved, db.otherSession, "reopen", 1, `,"resolution":20`, 422, "invalid_lifecycle_action")
		saved(t, resolved, db.session, "reopen", 1, "", "feedback", "reopened", 20, 30)
		refused(t, resolved, db.otherSession, "change_status", 2, `,"status":50,"resolution":30`, 422, "invalid_lifecycle_action")
		saved(t, resolved, db.otherSession, "change_status", 2, `,"status":50`, "in-progress", "reopened", 50, 30)
	})

	t.Run("closed source uses current ordinary admission and configured destination", func(t *testing.T) {
		// The second actor owns no reporter exception and is below the read-only override.
		db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, secondActor)
		const configured = `"reopen_status":30,"reopen_resolution":35,"resolution_order":[10,20,30,35],
			"resolution_keys":{"10":"open","20":"fixed","30":"reopened","35":"returned"}`
		for _, restriction := range []string{
			`"status_threshold":70`, `"target_status_thresholds":{"30":70}`, `"reopen_threshold":70`,
		} {
			policy("{"+configured+","+restriction+"}", `{"90":[30]}`)
			refused(t, closed, db.otherSession, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		}
		policy("{"+configured+"}", `{"90":[20]}`)
		refused(t, closed, db.otherSession, "reopen", 1, "", 403, "issue_lifecycle_forbidden")
		policy("{"+configured+"}", `{"90":[30]}`)
		refused(t, closed, db.otherSession, "reopen", 1, `,"status":20`, 422, "invalid_lifecycle_action")
		refused(t, closed, db.otherSession, "reopen", 1, `,"resolution":30`, 422, "invalid_lifecycle_action")
		saved(t, closed, db.otherSession, "reopen", 1, `,"status":30,"resolution":35`, "acknowledged", "returned", 30, 35)
	})
}
