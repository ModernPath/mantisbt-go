package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func lifecycleTestReader(t *testing.T, operator *pgxpool.Pool) (*IssueReader, *pgxpool.Pool) {
	t.Helper()
	cfg := operator.Config()
	schema := pgx.Identifier{cfg.ConnConfig.RuntimeParams["search_path"]}.Sanitize()
	role := pgx.Identifier{cfg.ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, "CREATE ROLE "+role+" NOLOGIN")
	t.Cleanup(func() {
		if _, err := operator.Exec(context.Background(), "DROP OWNED BY "+role+"; DROP ROLE "+role); err != nil {
			t.Error(err)
		}
	})
	attachmentExec(t, operator, "GRANT USAGE ON SCHEMA "+schema+" TO "+role)
	attachmentExec(t, operator, `GRANT SELECT ON issues, projects, project_members, project_actor_roles,
		project_issue_read_policies, project_issue_write_policies, issue_monitors TO `+role)
	attachmentExec(t, operator, `GRANT UPDATE (status, legacy_status, resolution, legacy_resolution, write_revision, updated_at) ON issues TO `+role)
	attachmentExec(t, operator, "GRANT INSERT ON issue_history TO "+role)
	attachmentExec(t, operator, "GRANT USAGE ON SEQUENCE issue_history_id_seq TO "+role)
	attachmentExec(t, operator, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+role)
	attachmentExec(t, operator, "GRANT EXECUTE ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) TO "+role)
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewIssueReader(pool, projectpostgres.New(pool), nil), pool
}

func lifecycleCode(code int) *int { return &code }

// Epic 943 S2/S3/S9/S10 cover these storage decisions together with their owning HTTP and browser tests.
func TestIssueLifecyclePostgresReopenThenOrdinary(t *testing.T) {
	operator := attachmentTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id, actor_id, role_level)
		VALUES ($1,'author',25),($1,'maintainer',55),($1,'peer',25)`, attachmentProject)
	attachmentExec(t, operator, `UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20
		WHERE id=$1::uuid`, attachmentIssue)
	reader, runtime := lifecycleTestReader(t, operator)
	draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.ReopenIssue}}
	result, err := reader.ChangeIssueLifecycle(t.Context(), "author", draft)
	if err != nil || result.ProjectID != attachmentProject || result.Revision != 2 || result.Transition.Status != 20 || result.Transition.Resolution != 30 {
		t.Fatalf("eligible reporter reopen = %+v, %v", result, err)
	}
	draft.Revision = 2
	draft.Request = issues.LifecycleRequest{Action: issues.ChangeStatus, Status: lifecycleCode(50)}
	result, err = reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft)
	if err != nil || result.Revision != 3 || result.Transition.Status != 50 || result.Transition.Resolution != 30 {
		t.Fatalf("ordinary change after Reopen = %+v, %v", result, err)
	}
	if _, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft); !errors.Is(err, issues.ErrIssueLifecycleStale) {
		t.Fatalf("stale authorized write = %v", err)
	}
	draft.Revision = 3
	draft.Request.Status = lifecycleCode(20)
	draft.Request.Resolution = lifecycleCode(30)
	if _, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft); !errors.Is(err, issues.ErrInvalidLifecycleAction) {
		t.Fatalf("forged ordinary Reopened resolution = %v", err)
	}
	var status, resolution string
	var legacyStatus, legacyResolution, events, changes, history int
	var revision int64
	if err := operator.QueryRow(t.Context(), `SELECT status, resolution, legacy_status, legacy_resolution, write_revision,
		(SELECT count(*) FROM issue_lifecycle_events WHERE issue_id=i.id),
		(SELECT count(*) FROM issue_changes WHERE issue_id=i.id),
		(SELECT count(*) FROM issue_history WHERE issue_id=i.id) FROM issues i WHERE i.id=$1`, attachmentIssue).Scan(
		&status, &resolution, &legacyStatus, &legacyResolution, &revision, &events, &changes, &history); err != nil {
		t.Fatal(err)
	}
	if status != "in-progress" || resolution != "reopened" || legacyStatus != 50 || legacyResolution != 30 ||
		revision != 3 || events != 2 || changes != 2 || history != 2 {
		t.Fatalf("committed lifecycle scope = %s/%d %s/%d revision %d with %d events, %d changes, %d activity rows",
			status, legacyStatus, resolution, legacyResolution, revision, events, changes, history)
	}
	var matchingFacts int
	if err := operator.QueryRow(t.Context(), `SELECT count(*) FROM issue_lifecycle_events event
		JOIN issue_changes change ON change.id=event.change_id AND change.issue_id=event.issue_id
		JOIN issue_history history ON history.issue_id=event.issue_id AND history.event_type=event.event_kind
		AND history.actor_id=event.actor_id AND history.created_at=event.occurred_at
		WHERE event.issue_id=$1 AND event.project_id=$2 AND change.occurred_at=event.occurred_at
		AND change.actor_id=event.actor_id AND (
			(change.revision=2 AND event.actor_id='author' AND event.event_kind='issue_reopened') OR
			(change.revision=3 AND event.actor_id='maintainer' AND event.event_kind='issue_status_changed'))`, attachmentIssue, attachmentProject).Scan(&matchingFacts); err != nil || matchingFacts != 2 {
		t.Fatalf("matching actor/time/project and generic audit identity = %d, %v", matchingFacts, err)
	}
	_, err = runtime.Exec(t.Context(), `SELECT id FROM issue_lifecycle_events`)
	var dbError *pgconn.PgError
	if !errors.As(err, &dbError) || dbError.Code != "42501" {
		t.Fatalf("runtime must not expose private event IDs: %v", err)
	}
}

func TestIssueLifecyclePostgresRollsBackAuditAndEventFailures(t *testing.T) {
	for _, action := range []issues.LifecycleAction{issues.ChangeStatus, issues.ReopenIssue} {
		t.Run(string(action), func(t *testing.T) {
			operator := attachmentTestPool(t)
			attachmentExec(t, operator, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1,'maintainer',55)`, attachmentProject)
			reader, _ := lifecycleTestReader(t, operator)
			draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
				Request: issues.LifecycleRequest{Action: action, Status: lifecycleCode(20)}}
			if action == issues.ReopenIssue {
				attachmentExec(t, operator, `UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20
					WHERE id=$1::uuid`, attachmentIssue)
			}
			var original string
			if err := operator.QueryRow(t.Context(), `SELECT to_jsonb(i)::text FROM issues i WHERE id=$1`, attachmentIssue).Scan(&original); err != nil {
				t.Fatal(err)
			}
			attachmentExec(t, operator, `CREATE FUNCTION refuse_lifecycle_write() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'fixture lifecycle fault'; END; $$`)
			for _, table := range []string{"issue_change_fields", "issue_history", "issue_lifecycle_events"} {
				t.Run(table, func(t *testing.T) {
					triggerTable := pgx.Identifier{table}.Sanitize()
					attachmentExec(t, operator, fmt.Sprintf(`CREATE TRIGGER reject_lifecycle_write BEFORE INSERT ON %s
						FOR EACH ROW EXECUTE FUNCTION refuse_lifecycle_write()`, triggerTable))
					t.Cleanup(func() {
						if _, err := operator.Exec(context.Background(), "DROP TRIGGER reject_lifecycle_write ON "+triggerTable); err != nil {
							t.Error(err)
						}
					})
					_, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft)
					var dbError *pgconn.PgError
					if !errors.As(err, &dbError) || dbError.Message != "fixture lifecycle fault" {
						t.Fatalf("expected injected failure on %s after the status write: %v", table, err)
					}
					var unchanged bool
					if err := operator.QueryRow(t.Context(), `SELECT to_jsonb(i)::text=$2
						AND NOT EXISTS (SELECT 1 FROM issue_history WHERE issue_id=i.id)
						AND NOT EXISTS (SELECT 1 FROM issue_changes WHERE issue_id=i.id)
						AND NOT EXISTS (SELECT 1 FROM issue_lifecycle_events WHERE issue_id=i.id)
						FROM issues i WHERE i.id=$1`, attachmentIssue, original).Scan(&unchanged); err != nil || !unchanged {
						t.Fatalf("issue fields, revision, timestamps and activity must all roll back: %v, %v", unchanged, err)
					}
				})
			}
			if result, err := reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft); err != nil || result.Revision != 2 {
				t.Fatalf("retry after rolling back each fault = %+v, %v", result, err)
			}
		})
	}
}

func TestIssueLifecyclePostgresKeepsUnavailableCasesScoped(t *testing.T) {
	operator := attachmentTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id, actor_id, role_level)
		VALUES ($1,'author',25),($1,'maintainer',55),($1,'peer',25)`, attachmentProject)
	attachmentExec(t, operator, `UPDATE issues SET visibility='private',status='resolved',resolution='fixed'
		WHERE id=$1::uuid`, attachmentIssue)
	reader, _ := lifecycleTestReader(t, operator)
	draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.ReopenIssue}}
	result, err := reader.ChangeIssueLifecycle(t.Context(), "peer", draft)
	if !errors.Is(err, issues.ErrIssueUnavailable) || result.ProjectID != "" {
		t.Fatalf("peer on hidden issue = %+v, %v", result, err)
	}
	draft.IssueID = otherAttachmentIssue
	draft.Request = issues.LifecycleRequest{Action: issues.ResolveIssue, Status: lifecycleCode(80), Resolution: lifecycleCode(20)}
	result, err = reader.ChangeIssueLifecycle(t.Context(), "maintainer", draft)
	if !errors.Is(err, issues.ErrLifecycleFields) || result.ProjectID != "" {
		t.Fatalf("resolve without verified required-field capability = %+v, %v", result, err)
	}
	var changes int
	if err := operator.QueryRow(t.Context(), `SELECT count(*) FROM issue_changes`).Scan(&changes); err != nil || changes != 0 {
		t.Fatalf("hidden and unverified operations must leave no changes: %d, %v", changes, err)
	}
}
