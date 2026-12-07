package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const unrelatedRelationshipIssue = "94600000-0000-4000-8000-000000000008"

func r3GrantRelationships(t *testing.T, operator *pgxpool.Pool) {
	t.Helper()
	role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, "GRANT SELECT ON issue_relationships TO "+role)
	attachmentExec(t, operator, "GRANT INSERT (source_issue_id,target_issue_id,relationship_type), UPDATE (relationship_type,version), DELETE ON issue_relationships TO "+role)
	attachmentExec(t, operator, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+role)
	attachmentExec(t, operator, "GRANT INSERT ON issue_relationship_activity TO "+role)
}

func relationshipRacePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	operator := dependencyTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,'developer',55)`, attachmentProject)
	attachmentExec(t, operator, `INSERT INTO issues(id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility)
		VALUES ($1,$2,$2,'author','Unrelated fixture','','','','new','open','public')`, unrelatedRelationshipIssue, attachmentProject)
	attachmentExec(t, operator, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,1)`, otherAttachmentIssue, unrelatedRelationshipIssue)
	attachmentExec(t, operator, `INSERT INTO issue_monitors(issue_id,actor_id) VALUES ($1,'peer'),($2,'maintainer'),($3,'developer')`, attachmentIssue, otherAttachmentIssue, unrelatedRelationshipIssue)
	attachmentExec(t, operator, `UPDATE issues SET updated_at='2000-01-01T00:00:00Z'`)
	return operator
}

type relationshipRaceFixture struct {
	name                      string
	parent                    string
	beforeParent, afterParent bool
	operation                 string
	maintainer                bool
}

func (f relationshipRaceFixture) call(reader *IssueReader, edgeID string) func(context.Context) error {
	return func(ctx context.Context) error {
		sibling := attachmentIssue
		if f.parent == attachmentIssue {
			sibling = otherAttachmentIssue
		}
		actor := "developer"
		if f.maintainer {
			actor = "maintainer"
		}
		switch f.operation {
		case "insert":
			return reader.PutIssueRelationship(ctx, actor, f.parent, sibling, issues.RelationshipParentOf)
		case "reverse":
			targetKind := issues.RelationshipParentOf
			if f.parent == otherAttachmentIssue {
				targetKind = issues.RelationshipChildOf
			}
			return reader.PutIssueRelationship(ctx, actor, f.parent, sibling, targetKind)
		default:
			return reader.RemoveIssueRelationship(ctx, actor, f.parent, edgeID, 1)
		}
	}
}

func r3ResolveResult(t *testing.T, ctx context.Context, result <-chan error, wantBlocked bool) {
	t.Helper()
	select {
	case err := <-result:
		if (wantBlocked && !errors.Is(err, issues.ErrLifecycleDependencies)) || (!wantBlocked && err != nil) {
			t.Fatalf("Resolve blocked=%t: %v", wantBlocked, err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func r3WriterResult(t *testing.T, ctx context.Context, result <-chan error, want error) {
	t.Helper()
	select {
	case err := <-result:
		if !errors.Is(err, want) {
			t.Fatalf("relationship mutation = %v, want %v", err, want)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// Stop the real relationship command before its second audit. This leaves its
// mutation uncommitted while an independent waiter attempts Resolve.
func r3PauseRelationshipAudit(t *testing.T, ctx context.Context, operator *pgxpool.Pool) (*pgxpool.Conn, int32) {
	t.Helper()
	attachmentExec(t, operator, `CREATE FUNCTION pause_r3_second_audit() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.issue_id='94600000-0000-4000-8000-000000000003'::uuid THEN
			PERFORM pg_advisory_xact_lock(issue_attachment_authorization_key(current_schema(), 'test','r3-audit'));
		END IF;
		RETURN NEW;
	END;
	$$;
	CREATE TRIGGER pause_r3_second_audit BEFORE INSERT ON issue_relationship_activity
	FOR EACH ROW EXECUTE FUNCTION pause_r3_second_audit()`)
	conn, err := operator.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock_all()`)
		conn.Release()
	})
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(issue_attachment_authorization_key(current_schema(), 'test','r3-audit'))`); err != nil {
		t.Fatal(err)
	}
	return conn, int32(conn.Conn().PgConn().PID())
}

func r3AwaitWriterGuards(t *testing.T, ctx context.Context, operator *pgxpool.Pool, blocker int32) int32 {
	t.Helper()
	waitForLifecycleBlock(t, ctx, operator, blocker, "INSERT INTO issue_relationship_activity%")
	var writerPID int32
	if err := operator.QueryRow(ctx, `SELECT pid FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))
		AND query LIKE 'INSERT INTO issue_relationship_activity%'`, blocker).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	for _, endpoint := range []string{attachmentIssue, otherAttachmentIssue} {
		var available bool
		// Unlock if a regression let this observer acquire the expected guard.
		if err := operator.QueryRow(ctx, `WITH probe AS MATERIALIZED (
			SELECT pg_try_advisory_lock(issue_attachment_authorization_key(current_schema(),'dependency',$1)) AS acquired
		) SELECT CASE WHEN acquired THEN pg_advisory_unlock(issue_attachment_authorization_key(current_schema(),'dependency',$1)) ELSE false END FROM probe`, endpoint).Scan(&available); err != nil {
			t.Fatal(err)
		}
		if available {
			t.Errorf("mutation omitted semantic endpoint guard for %s", endpoint)
		}
	}
	return writerPID
}

// TestCase c2ced330-69ad-48ee-9bf7-56ab80d46e9a, Epic 944 R3.
func TestIssueRelationshipLifecyclePostgresCommitOrder(t *testing.T) {
	for _, fixture := range []relationshipRaceFixture{
		{name: "insertion-from-high-uuid-parent", parent: otherAttachmentIssue, afterParent: true, operation: "insert"},
		{name: "reversal-old-parent", parent: otherAttachmentIssue, beforeParent: true, operation: "reverse"},
		{name: "reversal-new-parent", parent: attachmentIssue, afterParent: true, operation: "reverse"},
		{name: "removal-from-high-uuid-parent", parent: otherAttachmentIssue, beforeParent: true, operation: "remove"},
		{name: "insertion-allowed-after-resolution", parent: otherAttachmentIssue, afterParent: true, operation: "insert", maintainer: true},
		{name: "reversal-allowed-after-resolution", parent: attachmentIssue, afterParent: true, operation: "reverse", maintainer: true},
	} {
		for _, relationshipFirst := range []bool{true, false} {
			ordering := "resolve-first"
			if relationshipFirst && fixture.maintainer {
				continue
			}
			if relationshipFirst {
				ordering = "relationship-first"
			}
			t.Run(fixture.name+"/"+ordering, func(t *testing.T) {
				operator := relationshipRacePool(t)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var edgeID string
				if fixture.operation != "insert" {
					if err := operator.QueryRow(ctx, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
						VALUES ($1,$2,3) RETURNING id::text`, attachmentIssue, otherAttachmentIssue).Scan(&edgeID); err != nil {
						t.Fatal(err)
					}
				}
				mutated, resolved := make(chan error, 1), make(chan error, 1)
				locked, allowResolve := make(chan int32, 1), make(chan struct{})
				check := allowLifecycleFields
				if !relationshipFirst {
					check = func(ctx context.Context, query projects.Query, _, _, _ string, _ projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
						var pid int32
						if err := query.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
							return projects.LifecycleFieldsUnverified, err
						}
						locked <- pid
						select {
						case <-allowResolve:
							return projects.LifecycleFieldsAllowed, nil
						case <-ctx.Done():
							return projects.LifecycleFieldsUnverified, ctx.Err()
						}
					}
				}
				reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: check})
				r3GrantRelationships(t, operator)
				mutate := fixture.call(reader, edgeID)
				resolve := func() {
					_, err := reader.ChangeIssueLifecycle(ctx, "maintainer", dependencyResolveDraft(fixture.parent))
					resolved <- err
				}
				if relationshipFirst {
					observer, blocker := r3PauseRelationshipAudit(t, ctx, operator)
					go func() { mutated <- mutate(ctx) }()
					writerPID := r3AwaitWriterGuards(t, ctx, operator, blocker)
					go resolve()
					waitForLifecycleBlock(t, ctx, operator, writerPID, "SELECT id::text FROM issues WHERE id=ANY%")
					if _, err := observer.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
						t.Fatal(err)
					}
					r3WriterResult(t, ctx, mutated, nil)
					r3ResolveResult(t, ctx, resolved, fixture.afterParent)
					r3AssertGraph(t, ctx, operator, fixture, edgeID, true)
					return
				}

				go resolve()
				var resolverPID int32
				select {
				case resolverPID = <-locked:
				case err := <-resolved:
					t.Fatalf("Resolve did not reach guarded field check: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				go func() { mutated <- mutate(ctx) }()
				waitForLifecycleBlock(t, ctx, operator, resolverPID, "SELECT id::text FROM issues WHERE id IN%")
				close(allowResolve)
				r3ResolveResult(t, ctx, resolved, fixture.beforeParent)
				if !fixture.beforeParent && !fixture.maintainer {
					// Resolve made the initiating issue read-only for a Developer.
					r3WriterResult(t, ctx, mutated, issues.ErrRelationshipForbidden)
					r3AssertGraph(t, ctx, operator, fixture, edgeID, false)
					return
				}
				r3WriterResult(t, ctx, mutated, nil)
				r3AssertGraph(t, ctx, operator, fixture, edgeID, true)
				if fixture.beforeParent {
					go resolve()
					r3ResolveResult(t, ctx, resolved, fixture.afterParent)
				}
			})
		}
	}
}

func r3AssertGraph(t *testing.T, ctx context.Context, operator *pgxpool.Pool, fixture relationshipRaceFixture, edgeID string, applied bool) {
	t.Helper()
	var id string
	var kind int
	var version int64
	err := operator.QueryRow(ctx, `SELECT id::text,relationship_type,version FROM issue_relationships
		WHERE source_issue_id=$1 AND target_issue_id=$2`, attachmentIssue, otherAttachmentIssue).Scan(&id, &kind, &version)
	if (fixture.operation == "insert" && !applied) || (fixture.operation == "remove" && applied) {
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("expected no selected edge, got %q / %d / %d, %v", id, kind, version, err)
		}
		return
	}
	wantKind, wantVersion := 3, int64(1)
	if fixture.operation == "reverse" && applied {
		wantKind, wantVersion = 2, 2
	}
	if err != nil || id == "" || (edgeID != "" && id != edgeID) || kind != wantKind || version != wantVersion {
		t.Fatalf("persisted canonical edge = %q / %d / %d, %v", id, kind, version, err)
	}
}

// TestCase c2ced330-69ad-48ee-9bf7-56ab80d46e9a, Epic 944 R3.
func TestIssueRelationshipLifecyclePostgresExactRemovalAndAuditRollback(t *testing.T) {
	operator := relationshipRacePool(t)
	reader := dependencyTestReader(t, operator, lifecycleFieldFixture{check: allowLifecycleFields})
	r3GrantRelationships(t, operator)
	ctx := t.Context()
	var edgeID string
	if err := operator.QueryRow(ctx, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
		VALUES ($1,$2,3) RETURNING id::text`, attachmentIssue, otherAttachmentIssue).Scan(&edgeID); err != nil {
		t.Fatal(err)
	}
	const state = `SELECT jsonb_build_array(
		(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issues row),
		(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issue_relationships row),
		(SELECT jsonb_agg(to_jsonb(row) ORDER BY issue_id,actor_id) FROM issue_monitors row),
		(SELECT jsonb_agg(to_jsonb(row) ORDER BY id) FROM issue_relationship_activity row)
	)::text`
	var before, after string
	if err := operator.QueryRow(ctx, state).Scan(&before); err != nil {
		t.Fatal(err)
	}
	attachmentExec(t, operator, `CREATE FUNCTION refuse_r3_second_audit() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.issue_id='94600000-0000-4000-8000-000000000003'::uuid THEN
			RAISE EXCEPTION 'fixture refused second complementary audit' USING ERRCODE='P0001';
		END IF;
		RETURN NEW;
	END;
	$$;
	CREATE TRIGGER refuse_r3_second_audit BEFORE INSERT ON issue_relationship_activity
	FOR EACH ROW EXECUTE FUNCTION refuse_r3_second_audit()`)
	remove := relationshipRaceFixture{parent: otherAttachmentIssue, operation: "remove"}.call(reader, edgeID)
	var pgErr *pgconn.PgError
	if err := remove(ctx); !errors.As(err, &pgErr) || pgErr.Code != "P0001" || pgErr.Message != "fixture refused second complementary audit" {
		t.Fatalf("expected injected second-audit error, got %v", err)
	}
	if err := operator.QueryRow(ctx, state).Scan(&after); err != nil || after != before {
		t.Fatalf("failed second audit changed edge, activity, followers or endpoint rows: %v", err)
	}
	attachmentExec(t, operator, `DROP TRIGGER refuse_r3_second_audit ON issue_relationship_activity`)
	if err := remove(ctx); err != nil {
		t.Fatal(err)
	}
	var correct bool
	err := operator.QueryRow(ctx, `SELECT
		(SELECT count(*)=1 AND bool_and(source_issue_id=$2 AND target_issue_id=$3 AND relationship_type=1)
		 FROM issue_relationships) AND
		(SELECT count(*)=3 AND count(*) FILTER (WHERE id IN ($1,$2) AND write_revision=1 AND updated_at>'2000-01-01')=2
		 AND count(*) FILTER (WHERE id=$3 AND updated_at='2000-01-01')=1 FROM issues) AND
		(SELECT count(*)=3 AND count(*) FILTER (WHERE (issue_id,actor_id) IN (($1,'peer'),($2,'maintainer'),($3,'developer')))=3
		 FROM issue_monitors) AND
		(SELECT count(*)=2 AND count(DISTINCT event.created_at)=1 AND
		 bool_and(event.actor_id='developer' AND event.event_type='relationship_removed' AND event.next_kind IS NULL
		 AND event.created_at=endpoint.updated_at AND event.created_at>'2000-01-01' AND (
		 (event.issue_id=$1 AND event.sibling_id=$2 AND event.prior_kind=3) OR
		 (event.issue_id=$2 AND event.sibling_id=$1 AND event.prior_kind=2)))
		 FROM issue_relationship_activity event JOIN issues endpoint ON endpoint.id=event.issue_id)`,
		attachmentIssue, otherAttachmentIssue, unrelatedRelationshipIssue).Scan(&correct)
	if err != nil || !correct {
		t.Fatalf("selected removal did not preserve unrelated state and matching endpoint attribution: %v", err)
	}
}
