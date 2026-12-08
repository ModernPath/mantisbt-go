package web

import (
	"net/http"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueLifecycleFieldsHTTPTransitionPostgres(t *testing.T) {
	db, active := noteFixture(t)
	grantStatusConcurrencyWrites(t, db)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `GRANT SELECT, UPDATE ON project_lifecycle_field_policies, project_lifecycle_field_definitions TO `+db.role+`;
		GRANT SELECT, INSERT, UPDATE ON issue_lifecycle_field_values, issue_custom_filter_values, issue_custom_filter_fields TO `+db.role)

	db.exec(t, `INSERT INTO project_lifecycle_field_policies (project_id, policy_verified)
		VALUES ($1::uuid, true)
		ON CONFLICT (project_id) DO UPDATE SET policy_verified = true`, pilotProject)
	db.exec(t, `INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve)
		VALUES ($1::uuid, 'root_cause', 'Root Cause', 'string', true)`, pilotProject)
	db.exec(t, `INSERT INTO project_lifecycle_field_definitions (project_id, field_key, label, field_type, required_on_resolve, legacy_field_id)
		VALUES ($1::uuid, 'pr_num', 'PR #', 'integer', true, 801)`, pilotProject)

	profiles := app.IssueProfiles{Identity: db.server.sessions}
	policies := app.IssueMovePolicies{Reader: projectpostgres.New(db.pool)}
	reader := issuepostgres.NewIssueReader(db.pool, policies, profiles)
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}

	send := issueLifecycleHTTPS(t, db.server)
	sendStatus := func(issueID, payload string) (int, string) {
		t.Helper()
		headers := http.Header{
			"Origin":                  {testOrigin},
			"Content-Type":            {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, issueID, 1)},
		}
		code, _, body := send(http.MethodPatch, issueDetailPath+issueID+"/status", db.session, payload, headers)
		return code, body
	}

	// 1. Valid resolve with required string (root_cause) + integer (pr_num, legacy_field_id=801)
	code, body := sendStatus(active, `{"action":"resolve","revision":1,"status":80,"resolution":20,"fields":{"root_cause":"race-fix","pr_num":"42"}}`)
	if code != http.StatusOK {
		t.Fatalf("valid resolve with lifecycle fields returned HTTP %d %q", code, body)
	}

	var persisted bool
	if err := db.admin.QueryRow(t.Context(), `SELECT i.status = 'resolved' AND i.legacy_status = 80
		AND i.resolution = 'fixed' AND i.legacy_resolution = 20 AND i.write_revision = 2
		AND EXISTS (
			SELECT 1 FROM issue_lifecycle_field_values v
			JOIN project_lifecycle_field_definitions d ON d.id = v.field_id
			WHERE v.issue_id = i.id AND d.field_key = 'root_cause' AND v.value_text = 'race-fix'
		)
		AND EXISTS (
			SELECT 1 FROM issue_lifecycle_field_values v
			JOIN project_lifecycle_field_definitions d ON d.id = v.field_id
			WHERE v.issue_id = i.id AND d.field_key = 'pr_num' AND v.value_text = '42'
		)
		AND EXISTS (
			SELECT 1 FROM issue_custom_filter_values f
			WHERE f.issue_id = i.id AND f.legacy_field_id = 801 AND f.value = '42'
		)
		FROM issues i WHERE i.id = $1::uuid`, active).Scan(&persisted); err != nil || !persisted {
		t.Fatalf("atomic persistence check failed (persisted=%v, err=%v)", persisted, err)
	}

	// 2. Invalid integer field on another open issue -> rejected, stays new (10), 0 rows in issue_lifecycle_field_values
	other := workspaceFixtureID(802)
	code, body = sendStatus(other, `{"action":"resolve","revision":1,"status":80,"resolution":20,"fields":{"pr_num":"bad"}}`)
	if code != http.StatusUnprocessableEntity || body != "{\"error\":\"lifecycle_fields_unavailable\"}\n" {
		t.Fatalf("invalid field resolve returned HTTP %d %q", code, body)
	}

	var unchanged bool
	if err := db.admin.QueryRow(t.Context(), `SELECT i.status = 'new' AND i.write_revision = 1
		AND (SELECT count(*) FROM issue_lifecycle_field_values v WHERE v.issue_id = i.id) = 0
		AND (SELECT count(*) FROM issue_custom_filter_values f WHERE f.issue_id = i.id) = 0
		FROM issues i WHERE i.id = $1::uuid`, other).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("rejected transition mutated issue or field values (unchanged=%v, err=%v)", unchanged, err)
	}
}
