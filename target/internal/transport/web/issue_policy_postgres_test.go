package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepg "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
)

type pauseCategoryRead struct {
	projects.IssueReadPolicies
	reached chan struct{}
	resume  chan struct{}
}

func (p pauseCategoryRead) CategoryName(ctx context.Context, query projects.Query, project, category string) (string, error) {
	close(p.reached)
	select {
	case <-p.resume:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return p.IssueReadPolicies.CategoryName(ctx, query, project, category)
}

func testIssueDetailReadSnapshot(t *testing.T) {
	db, policies := projectDB(t)
	seedReadIssue(t, db, newIssue, publicProject, foreignCategory, firstActor, "public", "", "old reporter")
	server, session, _ := verifyProjectSessions(t)
	pause := pauseCategoryRead{policies, make(chan struct{}), make(chan struct{})}
	attachIssueDB(server, db, pause)
	type result struct {
		status int
		header http.Header
		body   string
	}
	response := make(chan result, 1)
	go func() {
		status, headers, body := getIssueResponse(server, newIssue, session)
		response <- result{status, headers, body}
	}()
	released := false
	defer func() {
		if !released {
			close(pause.resume)
		}
	}()
	select {
	case <-pause.reached:
	case fail := <-response:
		t.Fatalf("read returned before pause: %d %q", fail.status, fail.body)
	case <-time.After(5 * time.Second):
		t.Fatal("snapshot reader did not reach checkpoint")
	}

	// The separate setup connection commits both changes after the issue projection.
	db.exec(t, `BEGIN;
		UPDATE issues SET reporter_id=$1 WHERE id=$2;
		UPDATE issue_history SET actor_id=$1 WHERE issue_id=$2;
		COMMIT`, secondActor, newIssue)
	close(pause.resume)
	released = true
	var before issues.Details
	select {
	case completed := <-response:
		before = decodeIssueResponse(t, completed.status, completed.header, completed.body)
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not resume")
	}
	if before.Reporter != "reporter" || len(before.History) != 1 || before.History[0].Actor != "reporter" {
		t.Fatalf("in-flight request mixed issue and history snapshots: reporter %s, history %v", before.Reporter, before.History)
	}
	attachIssueDB(server, db, policies)
	status, headers, body := getIssueResponse(server, newIssue, session)
	after := decodeIssueResponse(t, status, headers, body)
	if after.Reporter != "observer" || len(after.History) != 1 || after.History[0].Actor != "observer" ||
		after.Visibility != "public" || after.History[0].Type != "issue_created" {
		t.Fatalf("fresh request did not see both committed changes: reporter %s, history %v", after.Reporter, after.History)
	}
}

func expectIssueAccess(t *testing.T, server *Server, token, issueID string, allowed bool) {
	t.Helper()
	if got := verifyReadOutcome(t, server, issueID, token, nil); got != allowed {
		t.Errorf("issue %s allowed = %t; want %t", issueID, got, allowed)
	}
}

func testIssueReadProjectAndPrivateGates(t *testing.T) {
	db, policies := projectDB(t)
	server, first, second := verifyProjectSessions(t)
	attachIssueDB(server, db, policies)
	public, own, private, nongated, disabled, unknown := legacyReadIssueID(701), legacyReadIssueID(703), legacyReadIssueID(704), legacyReadIssueID(705), legacyReadIssueID(706), legacyReadIssueID(709)
	seedReadIssue(t, db, public, publicProject, foreignCategory, secondActor, "public", "", "public")
	seedReadIssue(t, db, own, pilotProject, pilotCategory, firstActor, "private", "", "own")
	seedReadIssue(t, db, private, publicProject, foreignCategory, secondActor, "private", firstActor, "related private")
	seedReadIssue(t, db, nongated, otherPrivate, pilotCategory, firstActor, "private", "", "not a member")
	seedReadIssue(t, db, disabled, disabledProject, pilotCategory, firstActor, "public", "", "disabled")
	seedReadIssue(t, db, unknown, publicProject, foreignCategory, firstActor, "old-value", firstActor, "must never show")
	db.exec(t, "INSERT INTO issue_monitors VALUES ($1,$2)", private, firstActor)

	// A project with no configured policy preserves public and reporter-owned private access.
	expectIssueAccess(t, server, first, public, true)
	expectIssueAccess(t, server, first, own, true)
	expectIssueAccess(t, server, first, private, false)
	expectIssueAccess(t, server, first, nongated, false)
	expectIssueAccess(t, server, first, disabled, false)
	expectIssueAccess(t, server, first, unknown, false)

	db.exec(t, `INSERT INTO project_actor_roles VALUES ($1,25),($2,55);
		INSERT INTO project_issue_read_policies VALUES ($3,10,55,0,'none')`, firstActor, secondActor, publicProject)
	expectIssueAccess(t, server, first, public, true)
	expectIssueAccess(t, server, first, private, false)
	expectIssueAccess(t, server, second, private, true)
	foreign := legacyReadIssueID(708)
	seedReadIssue(t, db, foreign, publicProject, foreignCategory, firstActor, "private", "", "another reporter private")
	expectIssueAccess(t, server, second, foreign, true)
	db.exec(t, "UPDATE project_issue_read_policies SET limited_mode='project', limited_threshold=55 WHERE project_id=$1", publicProject)
	expectIssueAccess(t, server, first, private, false)
	db.exec(t, "UPDATE project_issue_read_policies SET private_threshold=10 WHERE project_id=$1", publicProject)
	expectIssueAccess(t, server, first, private, true)
	db.exec(t, "UPDATE project_issue_read_policies SET private_threshold=NULL WHERE project_id=$1", publicProject)
	expectIssueAccess(t, server, first, public, false)
	db.exec(t, "UPDATE project_issue_read_policies SET private_threshold=10, limited_mode='unknown' WHERE project_id=$1", publicProject)
	expectIssueAccess(t, server, first, public, false)
	db.exec(t, "UPDATE project_issue_read_policies SET limited_mode='none', limited_threshold=0 WHERE project_id=$1", publicProject)
	db.exec(t, "UPDATE project_actor_roles SET role_level=26 WHERE actor_id=$1", firstActor)
	expectIssueAccess(t, server, first, public, false)

	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	expectIssueAccess(t, server, first, own, false)
	if !verifyReadOutcome(t, server, public+"?project="+pilotProject, second, func(r *http.Request) {
		r.Header.Set("X-Actor-ID", firstActor)
	}) {
		t.Fatal("actual second actor's authorized public issue was denied")
	}
}

type scopedIssueSummary struct {
	IDs   []string
	Total int
}

func summarizeScopedIssues(t *testing.T, db *reportingDB, reader *issuepg.IssueReader, match string) scopedIssueSummary {
	t.Helper()
	ctx := context.Background()
	tx, err := db.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	scope, args, err := reader.AuthorizedIssues(ctx, tx, firstActor, publicProject, issues.ReadList)
	if err != nil {
		t.Fatal(err)
	}
	args = append(args, "%"+match+"%")
	var summary scopedIssueSummary
	err = tx.QueryRow(ctx, scope+`
		SELECT COALESCE(array_agg(id::text ORDER BY id),ARRAY[]::text[]), count(*)
		FROM authorized_issues WHERE status='new' AND summary LIKE $4`, args...).Scan(&summary.IDs, &summary.Total)
	if err != nil {
		t.Fatal(err)
	}
	return summary
}

// SR-327-0 shares its authorization boundary with every queue and filter consumer.
func testIssuePolicySharedReadBoundary(t *testing.T) {
	db, policies := projectDB(t)
	server, token, _ := verifyProjectSessions(t)
	reader := attachIssueDB(server, db, policies)
	seedLimitedReadIssues(t, db)
	unknown := legacyReadIssueID(700)
	seedReadIssue(t, db, unknown, publicProject, foreignCategory, firstActor, "old-value", "", "matrix assigned monitored")
	db.exec(t, `INSERT INTO project_actor_roles VALUES ($1,25);
		INSERT INTO project_issue_read_policies VALUES ($2,10,55,0,'none')`, firstActor, publicProject)
	cases := []struct {
		mode  string
		limit int
		queue []int
	}{
		{"none", 0, []int{701, 702, 703, 707}},
		{"project", 55, []int{701, 702, 703}},
		{"legacy_reporter", 26, []int{701}},
	}
	for _, test := range cases {
		t.Run(test.mode, func(t *testing.T) {
			db.exec(t, `UPDATE project_issue_read_policies SET limited_mode=$1,
				limited_threshold=$2 WHERE project_id=$3`, test.mode, test.limit, publicProject)
			var want []string
			for _, id := range test.queue {
				want = append(want, legacyReadIssueID(id))
			}
			for _, label := range []string{"", "matrix", "assigned", "monitored"} {
				got := summarizeScopedIssues(t, db, reader, label)
				ids := want
				if label == "assigned" || label == "monitored" {
					ids = nil
					if test.mode != "legacy_reporter" {
						number := 702
						if label == "monitored" {
							number = 703
						}
						ids = []string{legacyReadIssueID(number)}
					}
				}
				if got.Total != len(ids) || !slices.Equal(got.IDs, ids) {
					t.Errorf("scope %q = %+v; want %v", label, got, ids)
				}
			}
			for _, issue := range limitedReadIssues {
				expectIssueAccess(t, server, token, legacyReadIssueID(issue.id), issue.id != 707 || test.mode == "none")
			}
			expectIssueAccess(t, server, token, unknown, false)
		})
	}
}

func testIssueReadProjectionFailures(t *testing.T) {
	db, policies := projectDB(t)
	server, session, _ := verifyProjectSessions(t)
	attachIssueDB(server, db, policies)
	seedReadIssue(t, db, newIssue, publicProject, foreignCategory, firstActor, "public", "", "diagnostics to suppress")
	for _, change := range []struct {
		statement string
		values    []any
	}{
		{"UPDATE issues SET category_id=$1 WHERE id=$2", []any{pilotCategory, newIssue}},
		{"UPDATE issues SET category_id=$1, reporter_id=$2 WHERE id=$3", []any{foreignCategory, "missing-profile", newIssue}},
		{"UPDATE issues SET reporter_id=$1 WHERE id=$2; UPDATE issue_history SET actor_id=$3 WHERE issue_id=$2", []any{firstActor, newIssue, "missing-history-actor"}},
	} {
		db.exec(t, change.statement, change.values...)
		status, headers, body := getIssueResponse(server, newIssue, session)
		expectIssueResponse(t, status, headers, body, 500, `{"error":"issue_read_failed"}`+"\n")
	}
	for _, table := range []string{"project_members", "project_actor_roles", "project_issue_read_policies", "issue_monitors"} {
		var canWrite bool
		err := db.pool.QueryRow(context.Background(), "SELECT has_table_privilege($1, 'INSERT,UPDATE,DELETE')", table).Scan(&canWrite)
		if err != nil || canWrite {
			t.Errorf("runtime write access for %s: %t, %v", table, canWrite, err)
		}
	}
	db.exec(t, fmt.Sprintf("REVOKE SELECT ON issue_history FROM %s", db.role))
	status, headers, body := getIssueResponse(server, newIssue, session)
	expectIssueResponse(t, status, headers, body, 500, `{"error":"issue_read_failed"}`+"\n")
}
