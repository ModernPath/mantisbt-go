package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type issueMoveHTTPFixturePolicies struct{ *projectpostgres.Reader }

func (issueMoveHTTPFixturePolicies) IssueMoveThreshold(context.Context, projects.Query, string) (projects.Role, error) {
	return projects.Developer, nil
}

// The test adapter verifies a single explicit destination field mapping in the
// caller's actual transaction. Production Projects cannot supply this yet.
func (p issueMoveHTTPFixturePolicies) IssueMoveDestination(ctx context.Context, tx projects.Query, actor string, scope issues.IssueMoveScope) (issues.IssueMoveDestination, error) {
	if _, ok := tx.(pgx.Tx); !ok {
		return issues.IssueMoveDestination{}, errors.New("move fixture must use the active PostgreSQL transaction")
	}
	if _, err := p.LookupIn(ctx, tx, actor, scope.DestinationProjectID); err != nil {
		return issues.IssueMoveDestination{}, err
	}
	workflow, err := p.IssueWritePolicy(ctx, tx, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	access, err := p.ReadAccess(ctx, tx, actor, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	if len(access) != 1 || access[0].Role == nil || *access[0].Role < workflow.Lifecycle.ReportThreshold {
		return issues.IssueMoveDestination{}, projects.ErrUnavailable
	}

	var category string
	var sourceKind, destinationKind string
	err = tx.QueryRow(ctx, `SELECT destination.id::text, source_field.kind, destination_field.kind
		FROM project_categories destination
		JOIN project_categories source ON source.id=$1::uuid AND source.project_id=$2::uuid AND source.name=destination.name
		JOIN issue_custom_filter_fields source_field ON source_field.project_id=$2::uuid AND source_field.legacy_field_id=506
		JOIN issue_custom_filter_fields destination_field ON destination_field.project_id=$3::uuid AND destination_field.legacy_field_id=507
		WHERE destination.project_id=$3::uuid AND destination.enabled`,
		scope.Current.CategoryID, scope.SourceProjectID, scope.DestinationProjectID).Scan(&category, &sourceKind, &destinationKind)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	if sourceKind != "text" || destinationKind != "text" || len(scope.Current.Fields) != 1 ||
		scope.Current.Fields[0].ID != 506 || scope.Current.Fields[0].Text == nil {
		return issues.IssueMoveDestination{}, issues.ErrIssueMoveMapping
	}
	return issues.IssueMoveDestination{
		Category: issues.IssueMoveCategory{SourceEligibility: issues.IssueMoveCategoryIneligible, SameName: []string{category}},
		Workflow: workflow, FieldsVerified: true,
		Fields: []issues.IssueMoveFieldMapping{{
			SourceID: 506, Destination: issues.IssueMoveField{ID: 507, Text: scope.Current.Fields[0].Text},
		}},
	}, nil
}

// TestCase 38e049bb-e2bb-45ae-8a1a-fe25fe39be10.
func TestWorkspaceIssueMovePostgresRefusalsAndPrivateReceipt(t *testing.T) {
	db, issueID := noteFixture(t)
	const privateTitle = "Restricted destination issue title"
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25),($3,$4,25)`,
		pilotProject, secondActor, publicProject, firstActor)
	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_issue_read_policies (project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($1,25,25,0,'none'),($2,25,70,0,'none')`, pilotProject, publicProject)
	db.exec(t, `UPDATE issues SET summary=$2,reporter_id=$3,visibility='private',write_revision=2 WHERE id=$1`,
		issueID, privateTitle, secondActor)
	db.exec(t, `INSERT INTO issue_custom_filter_fields (project_id,legacy_field_id,kind) VALUES ($1,506,'text'),($2,507,'text')`,
		pilotProject, publicProject)
	db.exec(t, `INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,value) VALUES ($1,506,'guarded text')`, issueID)
	db.exec(t, `INSERT INTO issue_monitors (issue_id,actor_id) VALUES ($1,$2)`, issueID, secondActor)
	db.exec(t, `INSERT INTO issue_notes (issue_id,author_id,note,visibility) VALUES ($1,$2,'Existing note','private')`, issueID, secondActor)

	db.exec(t, `GRANT UPDATE (project_id,category_id,status,legacy_status,resolution,legacy_resolution,
		version,fixed_in_version,target_version,write_revision) ON issues TO `+db.role)
	db.exec(t, `GRANT INSERT,DELETE ON issue_custom_filter_values TO `+db.role)
	db.exec(t, `GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO `+db.role)
	db.exec(t, `GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO `+db.role)
	db.exec(t, `GRANT EXECUTE ON FUNCTION append_issue_move_event(uuid,bigint,uuid,uuid) TO `+db.role)
	db.exec(t, `REVOKE ALL ON issue_move_events FROM `+db.role)
	policies := issueMoveHTTPFixturePolicies{projectpostgres.New(db.pool)}
	reader := issuepostgres.NewIssueReader(db.pool, policies, app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueMove(reader); err != nil {
		t.Fatal(err)
	}
	db.server.AttachIssueRead(issues.NewReading(reader))

	snapshot := func() string {
		t.Helper()
		var observed string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.issue_id,f.legacy_field_id) FROM issue_custom_filter_values f),
			(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM issue_notes n),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_attachments a),
			(SELECT jsonb_agg(to_jsonb(m) ORDER BY m.issue_id,m.actor_id) FROM issue_monitors m),
			(SELECT jsonb_agg(to_jsonb(l) ORDER BY l.id) FROM issue_relationships l),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_note_activity h),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_attachment_activity h),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_relationship_activity h),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.actor_id,r.submission_key) FROM issue_note_receipts r),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.actor_id,r.submission_key) FROM issue_attachment_upload_receipts r),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.issue_id,r.field_key,r.version) FROM issue_field_revisions r),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_move_events e)
		)::text`).Scan(&observed)
		if err != nil {
			t.Fatal(err)
		}
		return observed
	}
	send := issueLifecycleHTTPS(t, db.server)
	move := func(actor, session, destination string, revision int64) (int, http.Header, string) {
		t.Helper()
		body := fmt.Sprintf(`{"revision":%d,"destination_project_id":%q}`, revision, destination)
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueMoveProofHeader: {db.server.issueMove.proof(actor, session, issueID, revision)}}
		return send(http.MethodPost, issueMovePath(issueID), session, body, headers)
	}
	status, _, initialRead := send(http.MethodGet, issueDetailPath+issueID, db.session, "", http.Header{})
	if status != http.StatusOK || !strings.Contains(initialRead, privateTitle) {
		t.Fatalf("source actor cannot read the private source issue: HTTP %d %q", status, initialRead)
	}
	initial := snapshot()
	for _, tc := range []struct {
		name, actor, session, destination, errorCode string
		revision                                     int64
		status                                       int
	}{
		{"same project", firstActor, db.session, pilotProject, "invalid_issue_move", 2, http.StatusUnprocessableEntity},
		{"disabled destination", firstActor, db.session, disabledProject, "issue_move_forbidden", 2, http.StatusForbidden},
		{"stale revision", firstActor, db.session, publicProject, "issue_revision_stale", 1, http.StatusConflict},
		{"source role below threshold", secondActor, db.otherSession, publicProject, "issue_move_forbidden", 2, http.StatusForbidden},
		{"undiscoverable destination", firstActor, db.session, otherPrivate, "issue_move_forbidden", 2, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, body := move(tc.actor, tc.session, tc.destination, tc.revision)
			if code != tc.status || body != "{\"error\":\""+tc.errorCode+"\"}\n" || snapshot() != initial {
				t.Fatalf("refusal returned HTTP %d %q or changed persistent state", code, body)
			}
		})
	}
	status, headers, body := move(firstActor, db.session, publicProject, 2)
	if status != http.StatusNoContent || body != "" {
		t.Fatalf("unreadable destination returned HTTP %d %q", status, body)
	}
	for _, header := range []string{"Location", "Content-Location", "Link", "ETag", "Content-Type"} {
		if len(headers.Values(header)) != 0 {
			t.Fatalf("no-content acknowledgement returned %s", header)
		}
	}
	for _, values := range headers {
		for _, value := range values {
			if strings.Contains(value, issueID) || strings.Contains(value, publicProject) || strings.Contains(value, privateTitle) {
				t.Fatal("no-content acknowledgement exposed destination metadata")
			}
		}
	}

	var committed bool
	err := db.admin.QueryRow(t.Context(), `SELECT i.project_id=$2 AND i.category_id=$3
		AND i.write_revision=3 AND i.visibility='private' AND i.summary=$4
		AND (SELECT count(*) FROM issue_move_events e WHERE e.issue_id=i.id AND e.source_project_id=$5
			AND e.destination_project_id=$2 AND e.actor_id=$6 AND e.note_id IS NULL)=1
		AND (SELECT count(*) FROM issue_history h WHERE h.issue_id=i.id AND h.actor_id=$6 AND h.event_type='issue_moved')=1
		AND EXISTS (SELECT 1 FROM issue_custom_filter_values f WHERE f.issue_id=i.id
			AND f.legacy_field_id=507 AND f.value='guarded text')
		FROM issues i WHERE i.id=$1`, issueID, publicProject, foreignCategory, privateTitle, pilotProject, firstActor).Scan(&committed)
	if err != nil || !committed {
		t.Fatalf("no-content response did not commit the authorized move: %v", err)
	}
	status, _, after := send(http.MethodGet, issueDetailPath+issueID, db.session, "", http.Header{})
	if status != http.StatusNotFound || after != "{\"error\":\"issue_unavailable\"}\n" {
		t.Fatalf("destination issue was visible to the mover: HTTP %d %q", status, after)
	}
}

func TestIssueInspectorMoveFormAndMoveExecution(t *testing.T) {
	db, issueID := noteFixture(t)
	db.exec(t, `GRANT SELECT ON project_issue_write_policies TO `+db.role+`;
		GRANT UPDATE (project_id,category_id,status,legacy_status,resolution,legacy_resolution,version,fixed_in_version,target_version,write_revision,updated_at) ON issues TO `+db.role+`;
		GRANT INSERT, DELETE ON issue_custom_filter_values TO `+db.role+`;
		GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO `+db.role+`;
		GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO `+db.role+`;
		GRANT EXECUTE ON FUNCTION append_issue_move_event(uuid, bigint, uuid, uuid) TO `+db.role+`;
		INSERT INTO project_categories (id, project_id, name, enabled)
			SELECT gen_random_uuid(), $1, c.name, true FROM project_categories c WHERE c.project_id=$2 LIMIT 1;
		UPDATE project_members SET role_level=55 WHERE project_id=$2 AND actor_id=$3;
		INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1, $3, 55) ON CONFLICT (project_id, actor_id) DO UPDATE SET role_level=55`,
		publicProject, pilotProject, firstActor)
	profiles := app.IssueProfiles{Identity: db.server.sessions}
	baseProjects := projectpostgres.New(db.pool)
	db.server.AttachProjects(baseProjects)
	reader := issuepostgres.NewIssueReader(db.pool, app.IssueMovePolicies{Reader: baseProjects}, profiles)
	db.server.AttachIssueRead(issues.NewReading(reader))
	if err := db.server.AttachIssueMove(reader); err != nil {
		t.Fatal(err)
	}

	insp := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject+"&issue="+issueID, "", db.session, nil)
	if insp.Code != http.StatusOK || !strings.Contains(insp.Body.String(), `id="issue-move-form"`) || !strings.Contains(insp.Body.String(), publicProject) {
		t.Fatalf("expected #issue-move-form with destination %s in Inspector (code=%d)", publicProject, insp.Code)
	}

	send := issueLifecycleHTTPS(t, db.server)
	headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
		issueMoveProofHeader: {db.server.issueMove.proof(firstActor, db.session, issueID, 1)}}
	code, _, body := send(http.MethodPost, issueMovePath(issueID), db.session,
		`{"destination_project_id":"`+publicProject+`","revision":1,"note":"Moved cleanly"}`, headers)
	if code != http.StatusOK || !strings.Contains(body, publicProject) {
		t.Fatalf("move via app.IssueMovePolicies failed: HTTP %d %q", code, body)
	}
}
