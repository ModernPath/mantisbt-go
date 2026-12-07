package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// Epic 942 A2. Uses the real Identity roster and runtime role, rather than a
// stub response from the candidate endpoint.
func TestWorkspaceIssueAssignmentCandidatesAndAdmission(t *testing.T) {
	db, _ := noteFixture(t)
	const global = "candidate-global"
	const disabled = "candidate-disabled"
	const demoted = "candidate-demoted"
	const outside = "candidate-outside"
	issueID := workspaceFixtureID(803)
	db.insert(t, 803, publicProject, foreignCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.exec(t, "UPDATE issues SET legacy_status=10 WHERE id=$1", issueID)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "INSERT INTO project_issue_write_policies (project_id,update_threshold,assign_threshold) VALUES ($1,70,55)", publicProject)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", publicProject, firstActor)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	account := func(id string, enabled bool) identity.Account {
		return identity.Account{ID: id, Username: id, Verifier: string(hash), Enabled: enabled}
	}
	accounts := []identity.Account{account(firstActor, true), account(global, true), account(disabled, false),
		account(demoted, true), account(outside, true)}
	want := make([]string, 0, 31)
	for n := 1; n <= 30; n++ {
		id := fmt.Sprintf("candidate-%02d", n)
		accounts = append(accounts, account(id, true))
		want = append(want, id)
		db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", publicProject, id)
	}
	want = append(want, global)
	db.exec(t, "INSERT INTO project_actor_roles (actor_id,role_level) VALUES ($1,55),($2,55),($3,40)", global, disabled, demoted)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", otherPrivate, outside)
	sessions, err := identity.New(accounts, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	session, ok, err := sessions.Begin(firstActor, testPassword, "")
	if err != nil || !ok {
		t.Fatalf("assignment actor sign-in failed: %v", err)
	}
	server := New(sessions, testAuthority, testOrigin)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: sessions})
	if err := server.AttachIssueEditing(reader); err != nil {
		t.Fatal(err)
	}

	send := issueLifecycleHTTPS(t, server)
	path := issueDetailPath + issueID
	page := func(after string) issues.IssueHandlerPage {
		t.Helper()
		cursor := url.Values{"q": {"candidate-"}}
		if after != "" {
			cursor.Set("after", after)
		}
		status, _, body := send(http.MethodGet, path+"/handlers?"+cursor.Encode(), session, "", http.Header{})
		var result issues.IssueHandlerPage
		if status != http.StatusOK || json.Unmarshal([]byte(body), &result) != nil {
			t.Fatalf("list candidate page: HTTP %d %q", status, body)
		}
		return result
	}
	first := page("")
	if len(first.Candidates) != 25 || first.Next == "" {
		t.Fatalf("first candidate page has %d candidates and cursor %q", len(first.Candidates), first.Next)
	}
	last := page(first.Next)
	if len(last.Candidates) != 6 || last.Next != "" {
		t.Fatalf("terminal candidate page has %d candidates and cursor %q", len(last.Candidates), last.Next)
	}
	observed := make([]string, 0, len(want))
	for _, entry := range append(first.Candidates, last.Candidates...) {
		observed = append(observed, entry.ID)
	}
	if !slices.Equal(observed, want) {
		t.Fatalf("candidate cursor traversed %v, want %v", observed, want)
	}

	issueState := func(dbRead interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) string {
		t.Helper()
		var state string
		err := dbRead.QueryRow(t.Context(), `SELECT jsonb_build_array(to_jsonb(i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h WHERE h.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f
			 JOIN issue_changes c ON c.id=f.change_id WHERE c.issue_id=i.id),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.field_key,r.version) FROM issue_field_revisions r WHERE r.issue_id=i.id)
		)::text FROM issues i WHERE i.id=$1`, issueID).Scan(&state)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}}
	proof := server.issueEdit.sign(firstActor, session, issueID, 1)
	assignment := func(handler string) string {
		return fmt.Sprintf(`{"revision":1,"form_token":%q,"assignee":%q}`, proof, handler)
	}
	start := issueState(db.admin)
	for _, handler := range []string{"unknown-candidate", disabled, demoted, outside} {
		status, _, body := send(http.MethodPatch, path, session, assignment(handler), headers)
		if status != http.StatusUnprocessableEntity || !strings.Contains(body, "issue_handler_unavailable") || issueState(db.admin) != start {
			t.Fatalf("refusal for %s changed issue state or returned HTTP %d %q", handler, status, body)
		}
	}
	status, _, body := send(http.MethodPatch, path, session,
		fmt.Sprintf(`{"revision":1,"form_token":%q,"summary":"Field edit"}`, proof), headers)
	if status != http.StatusForbidden || !strings.Contains(body, "issue_edit_forbidden") || issueState(db.admin) != start {
		t.Fatalf("assignment permission allowed a field edit or returned HTTP %d %q", status, body)
	}

	// Each operator transaction wins admission, as observed by PostgreSQL
	// blocking metadata. The request then evaluates the newly committed state.
	for _, race := range []struct {
		name, handler, sql, restore, code string
		status                            int
		lockIssue                         bool
		args                              []any
	}{
		{"editor role", global, "UPDATE project_members SET role_level=40 WHERE project_id=$1 AND actor_id=$2",
			"UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", "issue_edit_forbidden",
			http.StatusForbidden, false, []any{publicProject, firstActor}},
		{"candidate role", global, "UPDATE project_actor_roles SET role_level=40 WHERE actor_id=$1",
			"UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$1", "issue_handler_unavailable",
			http.StatusUnprocessableEntity, false, []any{global}},
		{"candidate membership", "candidate-30", "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2",
			"INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", "issue_handler_unavailable",
			http.StatusUnprocessableEntity, false, []any{publicProject, "candidate-30"}},
		{"policy threshold", global, "UPDATE project_issue_write_policies SET assign_threshold=70 WHERE project_id=$1",
			"UPDATE project_issue_write_policies SET assign_threshold=55 WHERE project_id=$1", "issue_edit_forbidden",
			http.StatusForbidden, true, []any{publicProject}},
		{"workflow state", global, "UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1",
			"UPDATE issues SET status='new',legacy_status=10 WHERE id=$1", "issue_edit_forbidden",
			http.StatusForbidden, false, []any{issueID}},
	} {
		t.Run(race.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			tx, err := db.admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if race.lockIssue {
				if _, err := tx.Exec(ctx, "SELECT id FROM issues WHERE id=$1::uuid FOR UPDATE", issueID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, race.sql, race.args...); err != nil {
				t.Fatal(err)
			}
			authorizedState := issueState(tx)
			type response struct {
				status int
				body   string
			}
			answer := make(chan response, 1)
			go func() {
				status, _, body := send(http.MethodPatch, path, session, assignment(race.handler), headers)
				answer <- response{status, body}
			}()
			waitForWorkspaceAssignmentBlock(t, ctx, tx, db.schema, int32(db.admin.PgConn().PID()))
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-answer:
				if got.status != race.status || !strings.Contains(got.body, race.code) || issueState(db.admin) != authorizedState {
					t.Fatalf("commit-before-admission returned HTTP %d %q or changed state", got.status, got.body)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			db.exec(t, race.restore, race.args...)
		})
	}
	status, _, body = send(http.MethodPatch, path, session, assignment(global), headers)
	var assignee string
	var revision int64
	err = db.admin.QueryRow(t.Context(), "SELECT assignee_id,write_revision FROM issues WHERE id=$1", issueID).
		Scan(&assignee, &revision)
	if status != http.StatusOK || err != nil || assignee != global || revision != 2 {
		t.Fatalf("assignment of an eligible later-page candidate returned HTTP %d %q, assignee=%q revision=%d err=%v",
			status, body, assignee, revision, err)
	}
}

func waitForWorkspaceAssignmentBlock(t *testing.T, ctx context.Context, tx pgx.Tx, schema string, blocker int32) {
	t.Helper()
	retry := time.NewTicker(10 * time.Millisecond)
	defer retry.Stop()
	for {
		var found bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE application_name=$1 AND $2=ANY(pg_blocking_pids(pid)))`, schema, blocker).Scan(&found)
		if err != nil {
			t.Fatal(err)
		}
		if found {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("assignment did not wait for the operator transaction: %v", ctx.Err())
		case <-retry.C:
		}
	}
}
