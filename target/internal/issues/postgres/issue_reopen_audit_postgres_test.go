package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type reopenAuditProfiles struct{}

func (reopenAuditProfiles) Username(actor string) (string, bool) {
	return "Reporter alias", actor == "author"
}

// Snapshot the fixture's entire persisted state, including any delivery relation
// the target may add later. PostgreSQL sequences are outside the contract.
func reopenAuditSnapshot(t *testing.T, operator *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := t.Context()
	tx, err := operator.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT tablename::text FROM pg_tables WHERE schemaname=current_schema()`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	snapshot := make(map[string]string, len(tables))
	for _, table := range tables {
		var state string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(document ORDER BY document),'[]')::text
			FROM (SELECT to_jsonb(row) AS document FROM `+pgx.Identifier{table}.Sanitize()+` row) fixtures`).Scan(&state); err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		snapshot[table] = state
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func reopenAuditAssertState(t *testing.T, operator *pgxpool.Pool, status string, legacyStatus int, resolution string, legacyResolution int, revision int64) time.Time {
	t.Helper()
	var actualStatus, actualResolution string
	var actualLegacyStatus, actualLegacyResolution int
	var actualRevision int64
	var updated time.Time
	err := operator.QueryRow(t.Context(), `SELECT status,legacy_status,resolution,legacy_resolution,write_revision,updated_at
		FROM issues WHERE id=$1`, attachmentIssue).Scan(&actualStatus, &actualLegacyStatus, &actualResolution, &actualLegacyResolution, &actualRevision, &updated)
	if err != nil || actualStatus != status || actualLegacyStatus != legacyStatus || actualResolution != resolution || actualLegacyResolution != legacyResolution || actualRevision != revision {
		t.Fatalf("state = %s/%d %s/%d revision %d, %v; want %s/%d %s/%d revision %d",
			actualStatus, actualLegacyStatus, actualResolution, actualLegacyResolution, actualRevision, err, status, legacyStatus, resolution, legacyResolution, revision)
	}
	return updated
}

func reopenAuditSetup(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool, *IssueReader) {
	t.Helper()
	operator := attachmentTestPool(t)
	attachmentExec(t, operator, `INSERT INTO project_members(project_id,actor_id,role_level) VALUES ($1,'author',25)`, attachmentProject)
	attachmentExec(t, operator, `INSERT INTO project_categories(id,project_id,name,enabled) VALUES ($1,$1,'Audit fixture',true)`, attachmentProject)
	attachmentExec(t, operator, `UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20,
		updated_at='2000-01-01' WHERE id=$1`, attachmentIssue)
	_, runtime := lifecycleTestReader(t, operator)
	role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, `GRANT SELECT ON project_categories,issue_note_policies,issue_notes,workspace_filter_policies,
		issue_history,issue_note_activity,issue_attachment_activity,issue_relationship_activity,issue_relationship_projection,
		issue_attachment_upload_policies TO `+role)
	attachmentExec(t, operator, `GRANT SELECT (id,issue_id,note_id,uploader_id,filename,media_type,byte_count) ON issue_attachments TO `+role)
	return operator, runtime, NewIssueReader(runtime, projectpostgres.New(runtime), reopenAuditProfiles{})
}

// TestCase 7d443df8-154b-4b73-ae98-25d135d67c5e verifies the reopen audit criterion in Epic 943.
func TestIssueReopenPostgresPrivateAndPublicAudit(t *testing.T) {
	operator, runtime, reader := reopenAuditSetup(t)
	ctx := t.Context()
	previousTime := reopenAuditAssertState(t, operator, "resolved", 80, "fixed", 20, 1)
	before := reopenAuditSnapshot(t, operator)
	draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.ReopenIssue}}
	result, err := reader.ChangeIssueLifecycle(ctx, "author", draft)
	if err != nil || result.ProjectID != attachmentProject || result.Revision != 2 || result.Transition.Status != 20 || result.Transition.Resolution != 30 {
		t.Fatalf("reopen = %+v, %v", result, err)
	}
	occurredAt := reopenAuditAssertState(t, operator, "feedback", 20, "reopened", 30, 2)
	if !occurredAt.After(previousTime) {
		t.Fatalf("reopen did not update durable timestamp: %v after %v", occurredAt, previousTime)
	}
	var aligned bool
	if err := operator.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(event.id<>event.change_id AND event.project_id=$2
		AND event.event_kind='issue_reopened' AND event.actor_id='author' AND change.actor_id='author' AND change.revision=2
		AND event.occurred_at=$3 AND change.occurred_at=$3 AND history.created_at=$3 AND history.actor_id='author'
		AND history.event_type='issue_reopened' AND (
			SELECT count(*)=2 AND count(*) FILTER (WHERE (field_key,previous_value #>> '{}',edited_value #>> '{}') IN (
				('status','resolved','feedback'),('resolution','fixed','reopened')))=2
			FROM issue_change_fields fields WHERE fields.change_id=change.id
		)) FROM issue_lifecycle_events event
		JOIN issue_changes change ON change.id=event.change_id AND change.issue_id=event.issue_id
		JOIN issue_history history ON history.issue_id=event.issue_id
		WHERE event.issue_id=$1`, attachmentIssue, attachmentProject, occurredAt).Scan(&aligned); err != nil || !aligned {
		t.Fatalf("private event, exact typed attribution and public activity = %t, %v", aligned, err)
	}
	for _, relation := range []string{"issue_lifecycle_events", "issue_changes", "issue_change_fields"} {
		var refused *pgconn.PgError
		if _, err := runtime.Exec(ctx, `SELECT 1 FROM `+pgx.Identifier{relation}.Sanitize()); !errors.As(err, &refused) || refused.Code != "42501" {
			t.Fatalf("runtime can access private relation %s: %v", relation, err)
		}
	}
	visible, err := reader.ReadIssue(ctx, "author", attachmentIssue)
	if err != nil || visible.Status != "feedback" || visible.Resolution != "reopened" || len(visible.History) != 1 {
		t.Fatalf("normal public issue read after reopen = %+v, %v", visible, err)
	}
	projected, err := json.Marshal(visible.History)
	if err != nil {
		t.Fatal(err)
	}
	var activity []map[string]string
	if err := json.Unmarshal(projected, &activity); err != nil {
		t.Fatal(err)
	}
	expectedPublic := map[string]string{"type": "issue_reopened", "actor": "Reporter alias", "occurred_at": occurredAt.UTC().Format(time.RFC3339Nano)}
	if len(activity) != 1 || !maps.Equal(activity[0], expectedPublic) {
		t.Fatalf("public metadata is not the exact allowlisted reopen activity: %s", projected)
	}
	committed := reopenAuditSnapshot(t, operator)
	if len(committed) != len(before) {
		t.Fatal("reopen changed the schema instead of only updating its scoped tables")
	}
	var changed []string
	for _, key := range slices.Sorted(maps.Keys(committed)) {
		if before[key] != committed[key] {
			changed = append(changed, key)
		}
	}
	if !slices.Equal(changed, []string{"issue_change_fields", "issue_changes", "issue_history", "issue_lifecycle_events", "issues"}) {
		t.Fatalf("reopen changed unexpected persistent inputs: %v", changed)
	}
	if _, err := reader.ChangeIssueLifecycle(ctx, "author", draft); !errors.Is(err, issues.ErrInvalidLifecycleAction) {
		t.Fatalf("duplicate old Reopen action should be refused after leaving resolved stage: %v", err)
	}
	if after := reopenAuditSnapshot(t, operator); !maps.Equal(after, committed) {
		t.Fatal("replaying the stale revision changed persisted state or emitted a duplicate activity or event")
	}
}

func TestIssueReopenPostgresAuditFailureAndStaleRevisionLeaveNoDeliveryInput(t *testing.T) {
	operator, _, reader := reopenAuditSetup(t)
	ctx := t.Context()
	draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.ReopenIssue}}
	attachmentExec(t, operator, `CREATE FUNCTION refuse_reopen_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture refused reopen %', TG_TABLE_NAME; END; $$`)
	before := reopenAuditSnapshot(t, operator)
	for _, table := range []string{"issue_history", "issue_lifecycle_events"} {
		t.Run(table, func(t *testing.T) {
			relation := pgx.Identifier{table}.Sanitize()
			attachmentExec(t, operator, `CREATE TRIGGER refuse_reopen_audit BEFORE INSERT ON `+relation+`
				FOR EACH ROW EXECUTE FUNCTION refuse_reopen_audit()`)
			t.Cleanup(func() {
				if _, err := operator.Exec(context.Background(), `DROP TRIGGER refuse_reopen_audit ON `+relation); err != nil {
					t.Error(err)
				}
			})
			result, err := reader.ChangeIssueLifecycle(t.Context(), "author", draft)
			var fault *pgconn.PgError
			if !errors.As(err, &fault) || fault.Code != "P0001" || fault.Message != "fixture refused reopen "+table || result.ProjectID != "" {
				t.Fatalf("reopen at injected %s failure = %+v, %v", table, result, err)
			}
			if after := reopenAuditSnapshot(t, operator); !maps.Equal(after, before) {
				t.Fatalf("reopen changed persisted state after failure on %s", table)
			}
		})
	}
	attachmentExec(t, operator, `UPDATE issues SET write_revision=2 WHERE id=$1`, attachmentIssue)
	current := reopenAuditSnapshot(t, operator)
	if _, err := reader.ChangeIssueLifecycle(ctx, "author", draft); !errors.Is(err, issues.ErrIssueLifecycleStale) {
		t.Fatalf("stale Reopen that otherwise remains valid = %v", err)
	}
	if after := reopenAuditSnapshot(t, operator); !maps.Equal(after, current) {
		t.Fatal("refused stale revision changed persisted state")
	}
	draft.Revision++
	if result, err := reader.ChangeIssueLifecycle(ctx, "author", draft); err != nil || result.Revision != 3 {
		t.Fatalf("retry after removing faults and refreshing revision = %+v, %v", result, err)
	}
}
