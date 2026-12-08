package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueResolvePostgresExplicitHandler(t *testing.T) {
	db, active := noteFixture(t)
	grantStatusConcurrencyWrites(t, db)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,NULL)`, pilotProject, secondActor)
	db.exec(t, `INSERT INTO project_actor_roles(actor_id,role_level) VALUES ($1,55)`, secondActor)
	profiles := app.IssueProfiles{Identity: db.server.sessions}
	base := projectpostgres.New(db.pool)
	reader := issuepostgres.NewIssueReader(db.pool, statusProjectionFieldFixture{base}, profiles)
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	resolve := func(issueID, body string) (int, string) {
		t.Helper()
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, issueID, 1)}}
		code, _, body := send(http.MethodPatch, issueDetailPath+issueID+"/status", db.session, body, headers)
		return code, body
	}
	const resolver = `{"action":"resolve","revision":1,"status":80,"resolution":20`
	withHandler := fmt.Sprintf(`%s,"handler":%q}`, resolver, secondActor)
	state := func(issue string) string {
		t.Helper()
		var state string
		if err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(to_jsonb(i),
			(SELECT count(*) FROM issue_changes WHERE issue_id=i.id),
			(SELECT count(*) FROM issue_history WHERE issue_id=i.id),
			(SELECT count(*) FROM issue_lifecycle_events WHERE issue_id=i.id))::text FROM issues i WHERE id=$1`, issue).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	refuse := func(body string, status int, errorCode string) {
		t.Helper()
		before := state(active)
		if code, response := resolve(active, body); code != status || response != fmt.Sprintf("{\"error\":%q}\n", errorCode) || state(active) != before {
			t.Fatalf("Resolve refusal: HTTP %d %q or state changed", code, response)
		}
	}
	db.exec(t, `INSERT INTO project_issue_write_policies(project_id,assign_threshold) VALUES ($1,70)`, pilotProject)
	refuse(withHandler, http.StatusForbidden, "issue_lifecycle_forbidden")
	db.exec(t, `UPDATE project_issue_write_policies SET assign_threshold=55 WHERE project_id=$1`, pilotProject)
	for _, handler := range []string{`null`, `""`, `" actor-fixture-2"`, `"actor\u0000"`, `"\uD800"`} {
		refuse(resolver+`,"handler":`+handler+`}`, http.StatusBadRequest, "invalid_issue_lifecycle")
	}
	refuse(resolver+`,"handler":"no-such-enabled-account"}`, http.StatusUnprocessableEntity, "lifecycle_handler_unavailable")
	refuse(fmt.Sprintf(`{"action":"change_status","revision":1,"status":20,"handler":%q}`, secondActor), http.StatusUnprocessableEntity, "invalid_lifecycle_action")

	// The candidate loses the site role inherited by their owning-project
	// membership. This writer takes only the candidate actor guard.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	before := state(active)
	gate, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(ctx, `UPDATE project_actor_roles SET role_level=40 WHERE actor_id=$1`, secondActor); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		status, resolution, handler := 80, 20, secondActor
		_, err := reader.ChangeIssueLifecycle(ctx, firstActor, issues.IssueLifecycleDraft{IssueID: active, Revision: 1,
			Request: issues.LifecycleRequest{Action: issues.ResolveIssue, Status: &status, Resolution: &resolution, Handler: &handler}})
		finished <- err
	}()
	statusRaceWaiter(t, ctx, gate, db.schema, int32(db.admin.PgConn().PID()))
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if !errors.Is(err, issues.ErrLifecycleHandler) || state(active) != before {
			t.Fatalf("Resolve after candidate role withdrawal = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	refuse(withHandler, http.StatusUnprocessableEntity, "lifecycle_handler_unavailable")
	db.exec(t, `UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$1`, secondActor)
	if code, body := resolve(active, withHandler); code != http.StatusOK || strings.Contains(body, secondActor) {
		t.Fatalf("Resolve with eligible explicit candidate = HTTP %d %q", code, body)
	}
	var committed bool
	if err := db.admin.QueryRow(ctx, `SELECT i.status='resolved' AND i.legacy_status=80 AND i.resolution='fixed' AND i.legacy_resolution=20
		AND i.assignee_id=$2 AND i.write_revision=2 AND EXISTS (
		 SELECT 1 FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id AND f.field_key='assignee'
		 JOIN issue_lifecycle_events e ON e.issue_id=c.issue_id AND e.change_id=c.id
		 JOIN issue_history h ON h.issue_id=c.issue_id AND h.created_at=c.occurred_at
		 WHERE c.issue_id=i.id AND c.revision=2 AND c.actor_id=$3 AND c.occurred_at=i.updated_at
		 AND f.previous_value='null'::jsonb AND f.edited_value=to_jsonb($2::text)
		 AND e.event_kind='issue_resolved' AND h.event_type=e.event_kind AND h.actor_id=$3
		) FROM issues i WHERE id=$1`, active, secondActor, firstActor).Scan(&committed); err != nil || !committed {
		t.Fatalf("explicit handler attribution: %v", err)
	}

	omitted := workspaceFixtureID(802)
	db.exec(t, `UPDATE issues SET assignee_id='retained-legacy-owner' WHERE id=$1`, omitted)
	if code, body := resolve(omitted, resolver+`}`); code != http.StatusOK {
		t.Fatalf("Resolve with omitted handler = HTTP %d %q", code, body)
	}
	var preserved bool
	if err := db.admin.QueryRow(ctx, `SELECT i.assignee_id='retained-legacy-owner' AND i.status='resolved' AND NOT EXISTS (
		 SELECT 1 FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id AND f.field_key='assignee'
		 WHERE c.issue_id=i.id) FROM issues i WHERE i.id=$1`, omitted).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("omitted handler value or attribution changed: %v", err)
	}
}

func TestIssueResolveClosePostgresWithoutRequiredFieldProvider(t *testing.T) {
	db, active := noteFixture(t)
	grantStatusConcurrencyWrites(t, db)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	resolved := workspaceFixtureID(802)
	db.exec(t, `UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20 WHERE id=$1`, resolved)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	for _, fixture := range []struct {
		id, label, activeControl, input string
	}{
		{active, "new", "change_status", `{"action":"resolve","revision":1,"status":80,"resolution":20}`},
		{resolved, "resolved", "reopen", `{"action":"close","revision":1}`},
	} {
		inspector := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject+"&issue="+fixture.id, "", db.session, nil)
		page := inspector.Body.String()
		if inspector.Code != http.StatusOK || !strings.Contains(page, `data-issue-status="`+fixture.label+`"`) ||
			!strings.Contains(page, `data-action="`+fixture.activeControl+`"`) {
			t.Fatalf("Inspector did not retain the expected available actions for %s", fixture.label)
		}
		headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
			issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, fixture.id, 1)}}
		code, _, body := send(http.MethodPatch, issueDetailPath+fixture.id+"/status", db.session, fixture.input, headers)
		if code != http.StatusUnprocessableEntity || body != "{\"error\":\"lifecycle_fields_unavailable\"}\n" {
			t.Fatalf("action without required-field metadata from %s = HTTP %d %q", fixture.label, code, body)
		}
		var unchanged bool
		if err := db.admin.QueryRow(t.Context(), `SELECT i.status=$2 AND i.write_revision=1 AND
			NOT EXISTS (SELECT 1 FROM issue_changes c WHERE c.issue_id=i.id) AND
			NOT EXISTS (SELECT 1 FROM issue_history h WHERE h.issue_id=i.id) AND
			NOT EXISTS (SELECT 1 FROM issue_lifecycle_events e WHERE e.issue_id=i.id)
			FROM issues i WHERE i.id=$1`, fixture.id, fixture.label).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("failed field admission changed the issue or activity: %v", err)
		}
	}
}

func TestIssueResolvePostgresRollsBackAuditAndEventFailuresThroughHTTPS(t *testing.T) {
	for _, table := range []string{"issue_changes", "issue_history", "issue_lifecycle_events"} {
		t.Run(table, func(t *testing.T) {
			db, active := noteFixture(t)
			grantStatusConcurrencyWrites(t, db)
			profiles := app.IssueProfiles{Identity: db.server.sessions}
			reader := issuepostgres.NewIssueReader(db.pool, statusProjectionFieldFixture{projectpostgres.New(db.pool)}, profiles)
			if err := db.server.AttachIssueLifecycle(reader); err != nil {
				t.Fatal(err)
			}
			db.exec(t, `CREATE OR REPLACE FUNCTION `+db.schema+`.fail_resolve_audit() RETURNS trigger AS $$
				BEGIN RAISE EXCEPTION 'injected resolve audit failure'; END;
				$$ LANGUAGE plpgsql;
				CREATE TRIGGER fail_resolve_audit_trig BEFORE INSERT ON `+db.schema+`.`+table+`
				FOR EACH ROW EXECUTE FUNCTION `+db.schema+`.fail_resolve_audit()`)
			send := issueLifecycleHTTPS(t, db.server)
			headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
				issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, active, 1)}}
			code, _, body := send(http.MethodPatch, issueDetailPath+active+"/status", db.session,
				`{"action":"resolve","revision":1,"status":80,"resolution":20}`, headers)
			if code != http.StatusInternalServerError {
				t.Fatalf("resolve with %s failure = HTTP %d %q, want 500", table, code, body)
			}
			var unchanged bool
			if err := db.admin.QueryRow(t.Context(), `SELECT i.status='new' AND i.write_revision=1 AND
				NOT EXISTS (SELECT 1 FROM issue_changes c WHERE c.issue_id=i.id) AND
				NOT EXISTS (SELECT 1 FROM issue_history h WHERE h.issue_id=i.id) AND
				NOT EXISTS (SELECT 1 FROM issue_lifecycle_events e WHERE e.issue_id=i.id)
				FROM issues i WHERE i.id=$1`, active).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("resolve failure on %s did not roll back atomically", table)
			}
		})
	}
}

func TestIssueInspectorResolveAndCloseHTML(t *testing.T) {
	db, active := noteFixture(t)
	grantStatusConcurrencyWrites(t, db)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	profiles := app.IssueProfiles{Identity: db.server.sessions}
	reader := issuepostgres.NewIssueReader(db.pool, statusProjectionFieldFixture{projectpostgres.New(db.pool)}, profiles)
	db.server.AttachIssueRead(issues.NewReading(reader))
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)

	// 1. Inspector renders Resolve option before resolve.
	insp1 := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject+"&issue="+active, "", db.session, nil)
	if insp1.Code != http.StatusOK || !strings.Contains(insp1.Body.String(), `data-action="resolve"`) || !strings.Contains(insp1.Body.String(), `data-resolution="20"`) {
		s := insp1.Body.String()
		i := strings.Index(s, "issue-lifecycle-form")
		if i < 0 { i = 0 }
		end := i + 500
		if end > len(s) { end = len(s) }
		t.Fatalf("expected Resolve option in Inspector (code=%d): %s", insp1.Code, s[i:end])
	}

	// 2. Resolve via HTTPS -> Inspector now renders #issue-close-form.
	h1 := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
		issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, active, 1)}}
	if code, _, body := send(http.MethodPatch, issueDetailPath+active+"/status", db.session, `{"action":"resolve","revision":1,"status":80,"resolution":20}`, h1); code != http.StatusOK {
		t.Fatalf("resolve HTTP %d %q", code, body)
	}
	insp2 := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject+"&issue="+active, "", db.session, nil)
	if insp2.Code != http.StatusOK || !strings.Contains(insp2.Body.String(), `id="issue-close-form"`) {
		t.Fatalf("expected #issue-close-form in Inspector after resolve")
	}

	// 3. Close via HTTPS -> Inspector omits #issue-close-form on reload.
	h2 := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"},
		issueLifecycleProofHeader: {db.server.issueLifecycle.proof(firstActor, db.session, active, 2)}}
	if code, _, body := send(http.MethodPatch, issueDetailPath+active+"/status", db.session, `{"action":"close","revision":2}`, h2); code != http.StatusOK {
		t.Fatalf("close HTTP %d %q", code, body)
	}
	insp3 := visit(db.server, http.MethodGet, workspacePath+"?project="+pilotProject+"&issue="+active, "", db.session, nil)
	if insp3.Code != http.StatusOK || strings.Contains(insp3.Body.String(), `id="issue-close-form"`) || !strings.Contains(insp3.Body.String(), `data-issue-status="closed"`) {
		t.Fatalf("expected closed status and no #issue-close-form after close")
	}
}
