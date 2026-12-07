package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

func grantStatusConcurrencyWrites(t *testing.T, db queueDB) {
	t.Helper()
	db.exec(t, `GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,
		resolution,legacy_resolution,write_revision,updated_at) ON issues TO `+db.role)
	db.exec(t, `GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb),
		append_issue_lifecycle_event(uuid,bigint,text),issue_dependency_has_unknown_relationship(uuid) TO `+db.role)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
}

func statusRaceWaiter(t *testing.T, ctx context.Context, observer pgx.Tx, schema string, blocker int32) int32 {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var pid int32
		err := observer.QueryRow(ctx, `WITH refresh AS MATERIALIZED (SELECT pg_stat_clear_snapshot())
			SELECT pid FROM refresh, pg_stat_activity WHERE application_name=$1 AND $2=ANY(pg_blocking_pids(pid))`, schema, blocker).Scan(&pid)
		if err == nil {
			return pid
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("expected the writer blocked by backend %d: %v", blocker, ctx.Err())
		}
	}
}

// Both real commands begin with revision 1. PostgreSQL observes their lock ordering.
// TestCase 505a759b-b249-4891-8581-299ca5c22eac.
func TestIssueStatusPostgresSharesRevisionWithAssignment(t *testing.T) {
	for _, first := range []string{"assigned", "feedback"} {
		t.Run(first+"-first", func(t *testing.T) {
			db, issueID := noteFixture(t)
			grantStatusConcurrencyWrites(t, db)
			db.exec(t, `INSERT INTO project_members(project_id,actor_id,role_level) VALUES ($1,$2,55)`, pilotProject, secondActor)
			db.exec(t, `UPDATE issues SET legacy_status=10,legacy_resolution=10 WHERE id=$1`, issueID)
			db.exec(t, `CREATE FUNCTION pause_status_revision() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN PERFORM pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(),'test','status-revision'));
				RETURN NEW; END; $$;
				CREATE TRIGGER pause_status_revision BEFORE UPDATE ON issues FOR EACH ROW EXECUTE FUNCTION pause_status_revision()`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			gate, err := db.admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.Background())
			if _, err := gate.Exec(ctx, `SELECT pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(),'test','status-revision'))`); err != nil {
				t.Fatal(err)
			}
			reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
			assign := func() error {
				handler := secondActor
				_, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issueID, Revision: 1, Assignee: &handler})
				return err
			}
			feedback := func() error {
				status := 20
				_, err := reader.ChangeIssueLifecycle(ctx, firstActor, issues.IssueLifecycleDraft{IssueID: issueID, Revision: 1,
					Request: issues.LifecycleRequest{Action: issues.ChangeStatus, Status: &status}})
				return err
			}
			winner, loser, stale := assign, feedback, issues.ErrIssueLifecycleStale
			wantStatus, wantCode, wantActivities, wantLifecycle := "in-progress", 50, "issue_edited", 0
			wantAssignee := secondActor
			if first == "feedback" {
				winner, loser, stale = feedback, assign, issues.ErrIssueEditStale
				wantStatus, wantCode, wantActivities, wantLifecycle = "feedback", 20, "issue_status_changed", 1
				wantAssignee = ""
			}
			win, lose := make(chan error, 1), make(chan error, 1)
			go func() { win <- winner() }()
			winnerPID := statusRaceWaiter(t, ctx, gate, db.schema, int32(db.admin.PgConn().PID()))
			go func() { lose <- loser() }()
			statusRaceWaiter(t, ctx, gate, db.schema, winnerPID)
			if err := gate.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			for _, outcome := range []struct {
				result <-chan error
				want   error
			}{{win, nil}, {lose, stale}} {
				select {
				case err := <-outcome.result:
					if !errors.Is(err, outcome.want) {
						t.Fatalf("competing write returned %v, want %v", err, outcome.want)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var persisted bool
			err = db.admin.QueryRow(ctx, `SELECT i.status=$2 AND i.legacy_status=$3 AND i.resolution='open' AND i.legacy_resolution=10
				AND i.write_revision=2 AND COALESCE(i.assignee_id,'')=$4 AND
				(SELECT count(*)=1 AND bool_and(actor_id=$5 AND revision=2 AND occurred_at=i.updated_at) FROM issue_changes WHERE issue_id=i.id) AND
				(SELECT count(*)=1 AND bool_and(actor_id=$5 AND event_type=$6 AND created_at=i.updated_at) FROM issue_history WHERE issue_id=i.id) AND
				(SELECT count(*)=$7 FROM issue_lifecycle_events WHERE issue_id=i.id) FROM issues i WHERE i.id=$1`,
				issueID, wantStatus, wantCode, wantAssignee, firstActor, wantActivities, wantLifecycle).Scan(&persisted)
			if err != nil || !persisted {
				t.Fatalf("only the winning revision and audit should commit: %v", err)
			}
		})
	}
}

type statusProjectionFieldFixture struct{ *projectpostgres.Reader }

func (statusProjectionFieldFixture) CheckLifecycleFields(context.Context, projects.Query, string, string, string, projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	return projects.LifecycleFieldsAllowed, nil
}

// Actual lifecycle writes advance one native and one imported issue through
// the Inspector's exact identity, saved numeric selectors and shared buckets.
// TestCase 505a759b-b249-4891-8581-299ca5c22eac.
func TestIssueStatusPostgresTransitionsKeepAllProjectionsAligned(t *testing.T) {
	db := openFilterDB(t)
	grantStatusConcurrencyWrites(t, db.queueDB)
	db.exec(t, `INSERT INTO project_issue_read_policies VALUES ($1,10,70,0,'none')`, pilotProject)
	db.exec(t, `INSERT INTO project_issue_write_policies(project_id,statuses,lifecycle) VALUES ($1,
		'[{"key":"new","code":10},{"key":"feedback","code":20},{"key":"acknowledged","code":30},
		{"key":"confirmed","code":40},{"key":"in-progress","code":50},{"key":"workflow-65","code":65},
		{"key":"resolved","code":80},{"key":"workflow-75","code":75},{"key":"closed","code":90}]',
		'{"resolution_order":[10,20,30,35],"resolution_keys":{"10":"open","20":"fixed","30":"reopened","35":"superseded"}}')`, pilotProject)
	const fresh, imported = 971, 972
	db.issue(t, fresh, firstActor, "Fresh lifecycle issue", "", "", "", "new", "public")
	db.issue(t, imported, firstActor, "Imported lifecycle issue", "", "", "", "confirmed", "public")
	db.issue(t, 973, secondActor, "Hidden lifecycle issue", "", "", "", "feedback", "private")
	db.exec(t, `UPDATE issues SET legacy_issue_id=NULL WHERE id=$1`, workspaceFixtureID(fresh))
	db.exec(t, `UPDATE issues SET legacy_status=10,legacy_resolution=10 WHERE id=$1`, workspaceFixtureID(imported))
	projectStore := projectpostgres.New(db.pool)
	reader := issuepostgres.NewIssueReader(db.pool, statusProjectionFieldFixture{projectStore}, app.IssueProfiles{Identity: db.server.sessions})
	db.access.IssueWritePolicy = projectStore.IssueWritePolicy
	_, provider := app.PilotCompatibility(20, false)
	db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, db.access, provider))
	if err := db.server.AttachIssueLifecycle(reader); err != nil {
		t.Fatal(err)
	}

	type phase struct {
		key, bucket string
		code        int
	}
	start := phase{"new", "new", 10}
	track := []phase{{"feedback", "in-progress", 20}, {"acknowledged", "in-progress", 30}, {"confirmed", "in-progress", 40},
		{"in-progress", "in-progress", 50}, {"workflow-65", "in-progress", 65}, {"resolved", "resolved", 80}, {"closed", "", 90}}
	const freshSearch, importedSearch = "Fresh lifecycle", "Imported lifecycle"
	check := func(t *testing.T, current [2]phase, resolution string, resolutionCode int) {
		t.Helper()
		const queueRoute = workspacePath + "?project=" + pilotProject
		counts := map[string]int{}
		for _, current := range current {
			counts[current.bucket]++
		}
		for _, bucket := range []string{"", "new", "in-progress", "resolved"} {
			path := queueRoute
			if bucket != "" {
				path += "&status=" + bucket
			}
			page := visit(db.server, http.MethodGet, path, "", db.session, nil)
			if page.Code != http.StatusOK {
				t.Fatalf("queue %s: %d %s", bucket, page.Code, page.Body.String())
			}
			for _, name := range []string{"new", "in-progress", "resolved"} {
				if label := fmt.Sprintf(`id="count-%s">%d</dd>`, name, counts[name]); !strings.Contains(page.Body.String(), label) {
					t.Fatalf("queue %q did not include %s", bucket, label)
				}
			}
			var matches []string
			for index, ordinal := range []int{fresh, imported} {
				if bucket == "" || current[index].bucket == bucket {
					matches = append(matches, workspaceFixtureID(ordinal))
				}
			}
			if rows := slices.Sorted(slices.Values(queueRowIDs(page.Body.String()))); !slices.Equal(rows, matches) {
				t.Fatalf("queue %q rows=%v want %v", bucket, rows, matches)
			}
		}
		for index, ordinal := range []int{fresh, imported} {
			status := current[index]
			page := visit(db.server, http.MethodGet, queueRoute+"&issue="+workspaceFixtureID(ordinal), "", db.session, nil)
			if page.Code != http.StatusOK {
				t.Fatalf("Inspector %d: %d", ordinal, page.Code)
			}
			expectWorkspaceText(t, page.Body.String(), `data-issue-status="`+status.key+`">`+status.key+`</dd>`)
			expectWorkspaceText(t, page.Body.String(), `data-issue-resolution="`+resolution+`">`+resolution+`</dd>`)
			text := [2]string{freshSearch, importedSearch}[index]
			selector := fmt.Sprintf("&status%%5B%%5D=%d&resolution%%5B%%5D=%d", status.code, resolutionCode)
			db.results(t, db.search(t, db.session, text, selector), db.session, ordinal)
			otherCode := 10
			if status.code == 10 {
				otherCode = 20
			}
			db.results(t, db.search(t, db.session, text, fmt.Sprintf("&status%%5B%%5D=%d", otherCode)), db.session)
		}
	}
	previous := [2]phase{start, start}
	check(t, previous, "open", 10)
	for index, destination := range track {
		t.Run(destination.key, func(t *testing.T) {
			current := [2]phase{destination, destination}
			if destination.code == 80 {
				current[1] = phase{"workflow-75", "resolved", 75}
			}
			for issueIndex, ordinal := range []int{fresh, imported} {
				request := issues.LifecycleRequest{Action: issues.ChangeStatus, Status: &current[issueIndex].code}
				resolution := 35
				switch destination.code {
				case 80:
					request.Action, request.Resolution = issues.ResolveIssue, &resolution
				case 90:
					request.Action = issues.CloseIssue
				}
				draft := issues.IssueLifecycleDraft{IssueID: workspaceFixtureID(ordinal), Revision: int64(index + 1), Request: request}
				result, err := reader.ChangeIssueLifecycle(t.Context(), firstActor, draft)
				if err != nil || result.Revision != int64(index+2) || result.Transition.Status != current[issueIndex].code {
					t.Fatalf("transition %d to %q = %+v, %v", ordinal, current[issueIndex].key, result, err)
				}
				resolutionKey, eventKind := "open", "issue_status_changed"
				var numericResolution *int
				if issueIndex == 1 {
					open := 10
					numericResolution = &open
				}
				if destination.code >= 80 {
					resolutionKey, numericResolution = "superseded", &resolution
					if destination.code == 80 {
						eventKind = "issue_resolved"
					} else {
						eventKind = "issue_closed"
					}
				}
				wantFields := 1
				if destination.code == 80 {
					wantFields = 2
				}
				var stored bool
				err = db.admin.QueryRow(t.Context(), `SELECT i.status=$2 AND i.legacy_status=$3 AND i.resolution=$4
					AND i.legacy_resolution IS NOT DISTINCT FROM $5::integer AND i.write_revision=$6 AND
					(SELECT count(*)=1 AND bool_and(c.actor_id=$7 AND c.occurred_at=i.updated_at AND e.actor_id=$7
					AND e.project_id=i.project_id AND e.event_kind=$8 AND e.occurred_at=i.updated_at
					AND h.actor_id=$7 AND h.event_type=$8 AND h.created_at=i.updated_at
					AND status.previous_value=to_jsonb($9::text) AND status.edited_value=to_jsonb($2::text)
					AND (SELECT count(*) FROM issue_change_fields WHERE change_id=c.id)=$10
					AND ($10=1 OR EXISTS (SELECT 1 FROM issue_change_fields f WHERE f.change_id=c.id AND f.field_key='resolution'
						AND f.previous_value=to_jsonb('open'::text) AND f.edited_value=to_jsonb($4::text))))
					FROM issue_changes c JOIN issue_lifecycle_events e ON e.issue_id=c.issue_id AND e.change_id=c.id
					JOIN issue_history h ON h.issue_id=c.issue_id AND h.created_at=c.occurred_at
					JOIN issue_change_fields status ON status.change_id=c.id AND status.field_key='status'
					WHERE c.issue_id=i.id AND c.revision=$6) FROM issues i WHERE i.id=$1`,
					draft.IssueID, current[issueIndex].key, current[issueIndex].code, resolutionKey, numericResolution,
					result.Revision, firstActor, eventKind, previous[issueIndex].key, wantFields).Scan(&stored)
				if err != nil || !stored {
					t.Fatalf("transition %d to %q did not align stored values, typed attribution, activity and private event: %v", ordinal, current[issueIndex].key, err)
				}

			}
			previous = current
			if destination.code < 80 {
				check(t, current, "open", 10)
			} else {
				check(t, current, "superseded", 35)
			}
		})
	}
}

// TestCase 505a759b-b249-4891-8581-299ca5c22eac.
func TestIssueStatusPostgresInspectorUsesOneSnapshot(t *testing.T) {
	verifyIssueInspectorEditSnapshot(t)
}
