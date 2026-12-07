package web

import (
	"encoding/json"
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase 05809e25-2b96-4633-848d-f60122da7c49 verifies the persisted lifecycle
// admission behind the ordinary protected HTTPS route.
func TestWorkspaceLifecyclePostgresAdmission(t *testing.T) {
	db, active := noteFixture(t)
	resolved := workspaceFixtureID(802)
	hidden, absent := workspaceFixtureID(803), workspaceFixtureID(804)
	db.insert(t, 803, pilotProject, pilotCategory, secondActor, "resolved", "private", "2025-01-15", "2025-01-15", false)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "UPDATE issues SET legacy_status=10,legacy_resolution=10 WHERE id=$1", active)
	// On the imported issue, numeric state is authoritative even when its
	// workspace label differs. The two issue rows initially share "new".
	db.exec(t, "UPDATE issues SET legacy_status=80,resolution='fixed',legacy_resolution=20 WHERE id IN ($1,$2)", resolved, hidden)
	db.exec(t, "GRANT UPDATE (status,legacy_status,resolution,legacy_resolution,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) TO "+db.role)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}

	allState := func() string {
		t.Helper()
		var observed string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.issue_id,r.field_key,r.version) FROM issue_field_revisions r),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e)
		)::text`).Scan(&observed)
		if err != nil {
			t.Fatal(err)
		}
		return observed
	}
	send := issueLifecycleHTTPS(t, db.server)
	headersFor := func(issueID string, revision int64) http.Header {
		return http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, issueID, revision)}}
	}
	submit := func(issueID, session, body string, headers http.Header) (int, string) {
		t.Helper()
		status, _, payload := send(http.MethodPatch, issueDetailPath+issueID+"/status", session, body, headers)
		return status, payload
	}
	refuse := func(issueID, session, body string, headers http.Header, status int, code string) {
		t.Helper()
		before := allState()
		got, payload := submit(issueID, session, body, headers)
		if got != status || payload != "{\"error\":\""+code+"\"}\n" || allState() != before {
			t.Fatalf("refusal for %s = HTTP %d %q or changed persistent state", body, got, payload)
		}
	}
	const feedback = `{"action":"change_status","revision":1,"status":20}`
	const reopen = `{"action":"reopen","revision":1}`
	const resolve = `{"action":"resolve","revision":1,"status":80,"resolution":20}`
	activeHeaders := headersFor(active, 1)
	resolvedHeaders := headersFor(resolved, 1)
	refuse(active, "", feedback, activeHeaders, http.StatusUnauthorized, "session_required")
	foreignOrigin := activeHeaders.Clone()
	foreignOrigin.Set("Origin", "https://different-origin.invalid")
	refuse(active, db.session, feedback, foreignOrigin, http.StatusForbidden, "invalid_origin")
	noOrigin := activeHeaders.Clone()
	noOrigin.Del("Origin")
	refuse(active, db.session, feedback, noOrigin, http.StatusForbidden, "invalid_origin")
	forged := activeHeaders.Clone()
	forged.Set(issueLifecycleProofHeader, "invalid-proof")
	refuse(active, db.session, feedback, forged, http.StatusForbidden, "invalid_form_token")
	refuse(active, db.session, feedback, resolvedHeaders, http.StatusForbidden, "invalid_form_token")
	refuse(active, db.otherSession, feedback, activeHeaders, http.StatusForbidden, "invalid_form_token")
	refuse(active, db.session, feedback, headersFor(active, 2), http.StatusForbidden, "invalid_form_token")

	refuse(active, db.session, reopen, activeHeaders, http.StatusUnprocessableEntity, "invalid_lifecycle_action")
	refuse(resolved, db.session, feedback, resolvedHeaders, http.StatusUnprocessableEntity, "invalid_lifecycle_action")
	refuse(resolved, db.session, resolve, resolvedHeaders, http.StatusUnprocessableEntity, "invalid_lifecycle_action")
	for _, issueID := range []string{hidden, absent} {
		refuse(issueID, db.session, resolve, headersFor(issueID, 1), http.StatusNotFound, "issue_unavailable")
		refuse(issueID, db.session, feedback, headersFor(issueID, 1), http.StatusNotFound, "issue_unavailable")
	}

	// A persisted target threshold applies to an ordinary status change.
	db.exec(t, `INSERT INTO project_issue_write_policies (project_id,lifecycle)
		VALUES ($1,'{"target_status_thresholds":{"20":70}}')`, pilotProject)
	refuse(active, db.session, feedback, activeHeaders, http.StatusForbidden, "issue_lifecycle_forbidden")
	db.exec(t, "DELETE FROM project_issue_write_policies WHERE project_id=$1", pilotProject)

	expectTransition := func(issueID, body string, headers http.Header, resolution int, resolutionKey, eventKind string) {
		t.Helper()
		code, payload := submit(issueID, db.session, body, headers)
		var response struct {
			Status     int
			Resolution int
			Revision   int64
		}
		if code != http.StatusOK || json.Unmarshal([]byte(payload), &response) != nil ||
			response.Status != 20 || response.Resolution != resolution || response.Revision != 2 {
			t.Fatalf("eligible request %s = HTTP %d %q", body, code, payload)
		}
		var storedStatus, storedResolution, event, activity string
		var storedStatusCode, storedResolutionCode, revision int
		err := db.admin.QueryRow(t.Context(), `SELECT i.status,i.legacy_status,i.resolution,i.legacy_resolution,i.write_revision,
			(SELECT h.event_type FROM issue_history h WHERE h.issue_id=i.id AND h.actor_id=$2),
			(SELECT e.event_kind FROM issue_lifecycle_events e JOIN issue_changes c ON c.issue_id=e.issue_id AND c.id=e.change_id
				WHERE e.issue_id=i.id AND c.revision=i.write_revision AND e.actor_id=$2 AND c.actor_id=$2)
			FROM issues i WHERE i.id=$1`, issueID, firstActor).Scan(&storedStatus, &storedStatusCode,
			&storedResolution, &storedResolutionCode, &revision, &activity, &event)
		if err != nil || storedStatus != "feedback" || storedStatusCode != 20 ||
			storedResolution != resolutionKey || storedResolutionCode != resolution || revision != 2 ||
			event != eventKind || activity != eventKind {
			t.Fatalf("persisted transition = %s/%d %s/%d revision=%d activity=%s protected=%s err=%v",
				storedStatus, storedStatusCode, storedResolution, storedResolutionCode, revision, activity, event, err)
		}
	}
	expectTransition(active, feedback, activeHeaders, 10, "open", "issue_status_changed")
	refuse(active, db.session, feedback, activeHeaders, http.StatusConflict, "issue_revision_stale")

	// The reporter can reopen their resolved issue after losing the role
	// required for an ordinary change. Reopen uses the configured default.
	db.exec(t, "UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	refuse(active, db.session, `{"action":"change_status","revision":2,"status":40}`, headersFor(active, 2),
		http.StatusForbidden, "issue_lifecycle_forbidden")
	expectTransition(resolved, reopen, resolvedHeaders, 30, "reopened", "issue_reopened")
}
