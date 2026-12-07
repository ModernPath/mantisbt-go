package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const hiddenDependencyProject = "94600000-0000-4000-8000-000000000007"

type lifecycleFieldFixture struct {
	*projectpostgres.Reader
	check func(context.Context, projects.Query, string, string, string, projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error)
}

func (f lifecycleFieldFixture) CheckLifecycleFields(ctx context.Context, query projects.Query, actor, projectID, issueID string, action projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	return f.check(ctx, query, actor, projectID, issueID, action)
}

func dependencyTestReader(t *testing.T, operator *pgxpool.Pool, check lifecycleFieldFixture) *IssueReader {
	t.Helper()
	_, runtime := lifecycleTestReader(t, operator)
	role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, "GRANT SELECT ON issue_relationship_projection TO "+role)
	attachmentExec(t, operator, "GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO "+role)
	check.Reader = projectpostgres.New(runtime)
	return NewIssueReader(runtime, check, nil)
}

func dependencyTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	operator := attachmentTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id, actor_id, role_level)
		VALUES ($1,'maintainer',70),($1,'peer',25)`, attachmentProject)
	return operator
}

func dependencyResolveDraft(issueID string) issues.IssueLifecycleDraft {
	return issues.IssueLifecycleDraft{IssueID: issueID, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.ResolveIssue, Status: lifecycleCode(80), Resolution: lifecycleCode(20)}}
}

// Epic 943 S5/S6 and Epic 944 L5. Normalized direction and hidden ownership
// determine admission even when the child is outside the actor's read scope.
func TestIssueLifecyclePostgresHiddenDependencyUsesOwningWorkflow(t *testing.T) {
	for _, direction := range []struct {
		name     string
		kind     int
		parentID string
		childID  string
	}{
		{"parent-as-source", 2, attachmentIssue, otherAttachmentIssue},
		{"parent-as-target", 3, otherAttachmentIssue, attachmentIssue},
	} {
		t.Run(direction.name, func(t *testing.T) {
			operator := dependencyTestPool(t)
			attachmentExec(t, operator, `INSERT INTO projects(id,name,enabled,is_public) VALUES ($1,'Hidden dependency',true,false)`, hiddenDependencyProject)
			attachmentExec(t, operator, `INSERT INTO project_issue_write_policies(project_id,lifecycle) VALUES ($1,'{"resolved_status":50}')`, hiddenDependencyProject)
			attachmentExec(t, operator, `UPDATE issues SET project_id=$1,visibility='private' WHERE id=$2`, hiddenDependencyProject, direction.childID)
			attachmentExec(t, operator, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,$3)`, attachmentIssue, otherAttachmentIssue, direction.kind)
			fieldDecision := projects.LifecycleFieldsDenied
			var actions []projects.LifecycleFieldAction
			reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: func(ctx context.Context, query projects.Query, actor, projectID, issueID string, action projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
				t.Helper()
				if actor != "maintainer" || projectID != attachmentProject || issueID != direction.parentID {
					t.Fatalf("field guard received unexpected scope %q / %q / %q", actor, projectID, issueID)
				}
				if _, ok := query.(pgx.Tx); !ok {
					t.Fatal("field guard did not receive the active transaction")
				}
				actions = append(actions, action)
				return fieldDecision, nil
			}})
			draft := dependencyResolveDraft(direction.parentID)
			if result, err := reader.ChangeIssueLifecycle(t.Context(), "peer", draft); !errors.Is(err, issues.ErrLifecycleForbidden) || result.ProjectID != "" || len(actions) != 0 {
				t.Fatalf("unauthorized action = %+v, %v, field calls %v", result, err, actions)
			}
			if result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft); !errors.Is(err, issues.ErrLifecycleFields) || result.ProjectID != "" || len(actions) != 1 {
				t.Fatalf("field denial = %+v, %v, field calls %v", result, err, actions)
			}
			fieldDecision = projects.LifecycleFieldsAllowed
			if result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft); !errors.Is(err, issues.ErrLifecycleDependencies) || result.ProjectID != "" || len(actions) != 2 {
				t.Fatalf("unresolved hidden child = %+v, %v, field calls %v", result, err, actions)
			}
			attachmentExec(t, operator, `UPDATE issues SET status='in-progress',legacy_status=50 WHERE id=$1`, direction.childID)
			result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft)
			if err != nil || result.Revision != 2 || result.ProjectID != attachmentProject || result.Transition.DependencyOverride || len(actions) != 3 || actions[2] != projects.LifecycleFieldsResolve {
				t.Fatalf("resolved at child project's threshold = %+v, %v, field calls %v", result, err, actions)
			}
			draft.Revision = 2
			draft.Request = issues.LifecycleRequest{Action: issues.CloseIssue}
			result, err = reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft)
			if err != nil || result.Revision != 3 || result.Transition.Status != 90 || len(actions) != 4 || actions[3] != projects.LifecycleFieldsClose {
				t.Fatalf("close with resolved hidden child = %+v, %v, field calls %v", result, err, actions)
			}
			var facts []string
			if err := operator.QueryRow(t.Context(), `SELECT array_agg(event_kind ORDER BY occurred_at) FROM issue_lifecycle_events WHERE issue_id=$1`, direction.parentID).Scan(&facts); err != nil || len(facts) != 2 || facts[0] != "issue_resolved" || facts[1] != "issue_closed" {
				t.Fatalf("committed lifecycle events = %v, %v", facts, err)
			}
		})
	}
}

func allowLifecycleFields(context.Context, projects.Query, string, string, string, projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	return projects.LifecycleFieldsAllowed, nil
}

func TestIssueLifecyclePostgresUnknownDependencyCannotBeOverridden(t *testing.T) {
	for _, fixture := range []struct {
		name  string
		kinds []int
	}{
		{"conflicting-known-types", []int{1, 2}},
		{"unsupported-type", []int{9}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			operator := dependencyTestPool(t)
			attachmentExec(t, operator, `INSERT INTO project_issue_write_policies(project_id,lifecycle) VALUES ($1,'{"allow_unresolved_children":true}')`, attachmentProject)
			for _, kind := range fixture.kinds {
				attachmentExec(t, operator, `INSERT INTO issue_relationship_import_rows(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,$3)`, attachmentIssue, otherAttachmentIssue, kind)
			}
			attachmentExec(t, operator, `INSERT INTO issue_relationship_quarantine(source_issue_id,target_issue_id) VALUES ($1,$2)`, attachmentIssue, otherAttachmentIssue)
			reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: allowLifecycleFields})
			if result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", dependencyResolveDraft(attachmentIssue)); !errors.Is(err, issues.ErrLifecycleDependencies) || result.ProjectID != "" {
				t.Fatalf("uncertain relationship with unresolved override = %+v, %v", result, err)
			}
			attachmentExec(t, operator, `DELETE FROM issue_relationship_quarantine WHERE source_issue_id=$1 AND target_issue_id=$2`, attachmentIssue, otherAttachmentIssue)
			attachmentExec(t, operator, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,2)`, attachmentIssue, otherAttachmentIssue)
			result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", dependencyResolveDraft(attachmentIssue))
			if err != nil || result.Revision != 2 || !result.Transition.DependencyOverride {
				t.Fatalf("verified unresolved child eligible for override = %+v, %v", result, err)
			}
		})
	}
}

// A transaction already holding the relationship or child write guards must
// win. The second transaction must read the resulting committed dependency.
func TestIssueLifecyclePostgresRechecksAfterDependencyWriter(t *testing.T) {
	for _, fixture := range []struct {
		name          string
		startWithEdge bool
	}{
		{"first-edge", false},
		{"child-status", true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			operator := dependencyTestPool(t)
			reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: allowLifecycleFields})
			const insertEdge = `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,2)`
			if fixture.startWithEdge {
				attachmentExec(t, operator, insertEdge, attachmentIssue, otherAttachmentIssue)
				attachmentExec(t, operator, `UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1`, otherAttachmentIssue)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			writer, err := operator.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			var writerPID int32
			if err := writer.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if fixture.startWithEdge {
				if _, err := reader.lockIssueWrite(ctx, writer, "maintainer", otherAttachmentIssue, ""); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(ctx, `UPDATE issues SET status='new',legacy_status=10 WHERE id=$1`, otherAttachmentIssue); err != nil {
					t.Fatal(err)
				}
			} else {
				pair := storedIssueRelationship{source: attachmentIssue, target: otherAttachmentIssue}
				if err := reader.guardRelationshipPair(ctx, writer, "maintainer", attachmentIssue, pair); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Exec(ctx, insertEdge, attachmentIssue, otherAttachmentIssue); err != nil {
					t.Fatal(err)
				}
			}
			type outcome struct {
				result issues.IssueLifecycleWriteResult
				err    error
			}
			finished := make(chan outcome, 1)
			go func() {
				result, err := reader.ChangeIssueLifecycle(ctx, "maintainer", dependencyResolveDraft(attachmentIssue))
				finished <- outcome{result, err}
			}()

			waitForLifecycleBlock(t, ctx, operator, writerPID, "SELECT id::text FROM issues WHERE id=ANY%")
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case after := <-finished:
				if !errors.Is(after.err, issues.ErrLifecycleDependencies) || after.result.ProjectID != "" {
					t.Fatalf("committed dependency write was not considered: %+v, %v", after.result, after.err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func waitForLifecycleBlock(t *testing.T, ctx context.Context, operator *pgxpool.Pool, blocker int32, query string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		if err := operator.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)) AND query LIKE $2)`, blocker, query).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

// The opposite ordering makes the actual 944 relationship command wait and
// reauthorize the now read-only parent before writing its first edge.
func TestIssueLifecyclePostgresFirstEdgeWriterRechecksResolvedParent(t *testing.T) {
	operator := dependencyTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id, actor_id, role_level)
		VALUES ($1,'developer',55)`, attachmentProject)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	locked := make(chan int32, 1)
	releaseParent := make(chan struct{})
	reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: func(ctx context.Context, query projects.Query, _, _, _ string, _ projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
		var pid int32
		if err := query.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			return projects.LifecycleFieldsUnverified, err
		}
		locked <- pid
		select {
		case <-releaseParent:
			return projects.LifecycleFieldsAllowed, nil
		case <-ctx.Done():
			return projects.LifecycleFieldsUnverified, ctx.Err()
		}
	}})
	parent := make(chan error, 1)
	go func() {
		_, err := reader.ChangeIssueLifecycle(ctx, "maintainer", dependencyResolveDraft(attachmentIssue))
		parent <- err
	}()
	var pid int32
	select {
	case pid = <-locked:
	case err := <-parent:
		t.Fatalf("Resolve did not reach its guarded field check: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	relationships := NewIssueReader(operator, projectpostgres.New(operator), nil)
	edge := make(chan error, 1)
	go func() {
		edge <- relationships.PutIssueRelationship(ctx, "developer", attachmentIssue, otherAttachmentIssue, 2)
	}()
	waitForLifecycleBlock(t, ctx, operator, pid, "SELECT id::text FROM issues WHERE id IN%")
	close(releaseParent)
	select {
	case err := <-parent:
		if err != nil {
			t.Fatalf("Resolve with no committed child = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-edge:
		if !errors.Is(err, issues.ErrRelationshipForbidden) {
			t.Fatalf("edge writer did not see resolved parent's read-only policy: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var revision, edges int
	if err := operator.QueryRow(ctx, `SELECT write_revision, (SELECT count(*) FROM issue_relationships)
		FROM issues WHERE id=$1`, attachmentIssue).Scan(&revision, &edges); err != nil || revision != 2 || edges != 0 {
		t.Fatalf("parent/edge database state = revision %d, edges %d, %v", revision, edges, err)
	}
}
