package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type closeAdmissionFieldFixture struct {
	*projectpostgres.Reader
	checks atomic.Int32
}

// The fixture is an explicit test dependency with a persisted required-value
// rule. It reads through the command's transaction and exposes only a decision.
func (f *closeAdmissionFieldFixture) CheckLifecycleFields(ctx context.Context, query projects.Query, actor, projectID, issueID string, action projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	if _, transactional := query.(pgx.Tx); !transactional || (actor != firstActor && actor != secondActor) || projectID != pilotProject || action != projects.LifecycleFieldsClose {
		return projects.LifecycleFieldsUnverified, fmt.Errorf("unexpected Close field policy scope: %q, %q, %q, %q", actor, projectID, issueID, action)
	}
	f.checks.Add(1)
	var checked bool
	var saved *string
	err := query.QueryRow(ctx, `SELECT mapping_verified,saved_value FROM close_admission_fixture_fields WHERE issue_id=$1`, issueID).Scan(&checked, &saved)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !checked) {
		return projects.LifecycleFieldsUnverified, nil
	}
	if err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	if saved == nil || *saved != "review-complete" {
		return projects.LifecycleFieldsDenied, nil
	}
	return projects.LifecycleFieldsAllowed, nil
}

// TestCase 8b2bd27a-2f7e-4ac7-b1d2-9d6e0dd284f8, Epic 943. The ordinary
// protected HTTPS route, real PostgreSQL policy and hidden dependency are used.
func TestIssueClosePostgresHTTPAdmission(t *testing.T) {
	db, ownerIssue := noteFixture(t)
	ordinaryIssue := workspaceFixtureID(802)
	grantStatusConcurrencyWrites(t, db)
	db.exec(t, `UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_members(project_id,actor_id,role_level) VALUES ($1,$2,25)`, pilotProject, secondActor)
	db.exec(t, `INSERT INTO project_issue_read_policies VALUES ($1,10,70,0,'none')`, pilotProject)
	db.insert(t, 803, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.insert(t, 804, pilotProject, pilotCategory, secondActor, "new", "private", "2025-01-15", "2025-01-15", false)
	active, hiddenChild := workspaceFixtureID(803), workspaceFixtureID(804)
	db.exec(t, `UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20 WHERE id IN ($1,$2)`, ownerIssue, ordinaryIssue)
	db.exec(t, `INSERT INTO project_issue_write_policies(project_id,update_threshold,statuses) VALUES ($1,70,
		'[{"key":"new","code":10},{"key":"feedback","code":20},{"key":"in-progress","code":50},
		{"key":"resolved","code":80},{"key":"closed","code":90},{"key":"workflow-95","code":95}]')`, pilotProject)
	policy := func(ownerClose, unresolvedOverride, allowedEdge bool) {
		t.Helper()
		workflow := `{}`
		if !allowedEdge {
			workflow = `{"80":[20]}`
		}
		db.exec(t, `UPDATE project_issue_write_policies SET lifecycle=jsonb_build_object(
			'allow_reporter_close',$2::boolean,'allow_unresolved_children',$3::boolean,'status_threshold',55,
			'target_status_thresholds',jsonb_build_object('90',70),'report_threshold',70),workflow=$4::jsonb WHERE project_id=$1`,
			pilotProject, ownerClose, unresolvedOverride, workflow)
	}
	policy(true, false, true)
	db.exec(t, `CREATE TABLE close_admission_fixture_fields (issue_id uuid PRIMARY KEY REFERENCES issues(id),mapping_verified boolean NOT NULL,saved_value text)`)
	db.exec(t, `GRANT SELECT ON close_admission_fixture_fields TO `+db.role)
	check := &closeAdmissionFieldFixture{Reader: projectpostgres.New(db.pool)}
	reader := issuepostgres.NewIssueReader(db.pool, check, app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	closeRequest := func(issueID, actor, session, body string, revision int64) (int, string) {
		t.Helper()
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(actor, session, issueID, revision)}}
		code, _, body := send(http.MethodPatch, issueDetailPath+issueID+"/status", session, body, headers)
		return code, body
	}
	state := func() string {
		t.Helper()
		var state string
		if err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issues row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issue_history row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issue_changes row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY change_id,field_key) FROM issue_change_fields row),
			(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issue_lifecycle_events row)
		)::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	const close = `{"action":"close","revision":1}`
	refuse := func(reason, issueID, actor, session, body string, revision int64, wantStatus int, wantCode string, expectFieldCheck bool) {
		t.Helper()
		before, checks := state(), check.checks.Load()
		if expectFieldCheck {
			checks++
		}
		code, response := closeRequest(issueID, actor, session, body, revision)
		if code != wantStatus || response != fmt.Sprintf("{\"error\":%q}\n", wantCode) || state() != before || check.checks.Load() != checks {
			t.Fatalf("%s: Close returned HTTP %d %q, changed persisted data, or reached incorrect field check phase", reason, code, response)
		}
	}
	ownerRefusal := func(reason, body string, status int, code string, fieldCheck bool) {
		t.Helper()
		refuse(reason, ownerIssue, firstActor, db.session, body, 1, status, code, fieldCheck)
	}
	ownerRefusal("resolved to non-Close target", `{"action":"close","revision":1,"status":20}`, 422, "invalid_lifecycle_action", false)
	ownerRefusal("closed-family target is not configured Closed", `{"action":"close","revision":1,"status":95}`, 422, "invalid_lifecycle_action", false)
	ownerRefusal("ordinary action may not impersonate Close", `{"action":"change_status","revision":1,"status":90}`, 422, "invalid_lifecycle_action", false)
	refuse("owner below resolved range", active, firstActor, db.session, `{"action":"close","revision":1,"resolution":20}`, 1, 403, "issue_lifecycle_forbidden", false)
	refuse("nonowner below ordinary threshold", ordinaryIssue, secondActor, db.otherSession, close, 1, 403, "issue_lifecycle_forbidden", false)
	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, secondActor)
	refuse("nonowner meets ordinary threshold but misses close target threshold", ordinaryIssue, secondActor, db.otherSession, close, 1, 403, "issue_lifecycle_forbidden", false)
	policy(false, false, true)
	ownerRefusal("reporter exception disabled", close, 403, "issue_lifecycle_forbidden", false)
	policy(true, false, false)
	ownerRefusal("owner exception still requires a reachable workflow edge", close, 403, "issue_lifecycle_forbidden", false)
	policy(true, false, true)

	ownerRefusal("effective rule absent", close, 422, "lifecycle_fields_unavailable", true)
	db.exec(t, `INSERT INTO close_admission_fixture_fields VALUES ($1,false,'review-complete'),($2,true,'review-complete')`, ownerIssue, ordinaryIssue)
	ownerRefusal("mapping unresolved despite a present saved value", close, 422, "lifecycle_fields_unavailable", true)
	db.exec(t, `UPDATE close_admission_fixture_fields SET mapping_verified=true,saved_value=NULL WHERE issue_id=$1`, ownerIssue)
	ownerRefusal("required value missing", close, 422, "lifecycle_fields_unavailable", true)
	db.exec(t, `UPDATE close_admission_fixture_fields SET saved_value='invalid fixture value' WHERE issue_id=$1`, ownerIssue)
	ownerRefusal("required value invalid", close, 422, "lifecycle_fields_unavailable", true)
	db.exec(t, `UPDATE close_admission_fixture_fields SET saved_value='review-complete' WHERE issue_id=$1`, ownerIssue)

	db.exec(t, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,2)`, ownerIssue, hiddenChild)
	if _, err := reader.ReadIssue(t.Context(), firstActor, hiddenChild); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("dependency child must stay hidden from reporter: %v", err)
	}
	ownerRefusal("verified unresolved hidden child and override off", close, 422, "lifecycle_dependencies_blocked", true)
	policy(true, true, true)
	admit := func(issueID, actor, session, body, status string, statusCode int) {
		t.Helper()
		checks := check.checks.Load()
		code, body := closeRequest(issueID, actor, session, body, 1)
		var response struct {
			ProjectID                    string `json:"project_id"`
			Revision, Status, Resolution int
		}
		if code != http.StatusOK || json.Unmarshal([]byte(body), &response) != nil || response.ProjectID != pilotProject || response.Revision != 2 || response.Status != statusCode || response.Resolution != 20 || check.checks.Load() != checks+1 || strings.Contains(body, hiddenChild) {
			t.Fatalf("permitted Close = HTTP %d %q or missed scoped field verification", code, body)
		}
		var saved bool
		if err := db.admin.QueryRow(t.Context(), `SELECT status=$3 AND legacy_status=$4 AND resolution='fixed'
			AND legacy_resolution=20 AND write_revision=2 AND (SELECT count(*)=1 AND bool_and(event_kind='issue_closed' AND actor_id=$2)
			FROM issue_lifecycle_events WHERE issue_id=i.id) FROM issues i WHERE i.id=$1`, issueID, actor, status, statusCode).Scan(&saved); err != nil || !saved {
			t.Fatalf("successful Close did not commit the expected state and actor: %v", err)
		}
	}
	admit(ownerIssue, firstActor, db.session, close, "closed", 90)
	refuse("already closed", ownerIssue, firstActor, db.session, `{"action":"close","revision":2}`, 2, 422, "invalid_lifecycle_action", false)
	policy(false, false, true)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, secondActor)
	admit(ordinaryIssue, secondActor, db.otherSession, close, "closed", 90)
	// The same eligible nonowner can close directly from active when a
	// permitted final resolution and a different configured target apply.
	db.exec(t, `UPDATE project_issue_write_policies SET lifecycle=lifecycle ||
		'{"closed_status":95,"target_status_thresholds":{"95":70}}'::jsonb WHERE project_id=$1`, pilotProject)
	db.exec(t, `INSERT INTO close_admission_fixture_fields VALUES ($1,true,'review-complete')`, active)
	admit(active, secondActor, db.otherSession, `{"action":"close","revision":1,"resolution":20}`, "workflow-95", 95)
}
