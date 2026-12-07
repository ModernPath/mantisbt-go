package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// TestCase e969c99e-8f15-46d7-a43c-44ba8b191738, Epic 943. The child predicate
// and field check run inside the actual restricted Close write transaction.
func TestIssueClosePostgresPersistsExactAuditAndRollsBackLateFailures(t *testing.T) {
	operator, runtime, _ := reopenAuditSetup(t)
	role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, "GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO "+role)
	attachmentExec(t, operator, `INSERT INTO project_issue_write_policies(project_id,lifecycle) VALUES ($1,'{"allow_reporter_close":true}')`, attachmentProject)
	attachmentExec(t, operator, `UPDATE issues SET resolution='unable-to-reproduce',legacy_resolution=40 WHERE id=$1`, attachmentIssue)
	fieldReads := 0
	fieldProvider := lifecycleFieldFixture{Reader: projectpostgres.New(runtime), check: func(_ context.Context, query projects.Query, actor, projectID, issueID string, action projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
		if _, ok := query.(pgx.Tx); !ok || actor != "author" || projectID != attachmentProject || issueID != attachmentIssue || action != projects.LifecycleFieldsClose {
			return projects.LifecycleFieldsUnverified, fmt.Errorf("Close field verification escaped its transaction or issue scope: %q %q %q %q", actor, projectID, issueID, action)
		}
		fieldReads++
		return projects.LifecycleFieldsAllowed, nil
	}}
	reader := NewIssueReader(runtime, fieldProvider, reopenAuditProfiles{})
	ctx := t.Context()
	draft := issues.IssueLifecycleDraft{IssueID: attachmentIssue, Revision: 1,
		Request: issues.LifecycleRequest{Action: issues.CloseIssue}}
	beforeTime := reopenAuditAssertState(t, operator, "resolved", 80, "unable-to-reproduce", 40, 1)
	before := reopenAuditSnapshot(t, operator)
	for _, invalid := range []int{10, 30, 999} {
		draft.Request.Resolution = &invalid
		result, err := reader.ChangeIssueLifecycle(ctx, "author", draft)
		if !errors.Is(err, issues.ErrInvalidLifecycleAction) || result.ProjectID != "" || fieldReads != 0 {
			t.Fatalf("Close with incompatible final value %d = %+v, %v, field checks %d", invalid, result, err, fieldReads)
		}
		if after := reopenAuditSnapshot(t, operator); !maps.Equal(after, before) {
			t.Fatalf("incompatible final value %d changed persisted state", invalid)
		}
	}
	draft.Request.Resolution = nil

	attachmentExec(t, operator, `CREATE FUNCTION refuse_close_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture refused close %', TG_TABLE_NAME; END; $$`)
	for _, relation := range []string{"issue_change_fields", "issue_history", "issue_lifecycle_events"} {
		t.Run(relation, func(t *testing.T) {
			relationName := pgx.Identifier{relation}.Sanitize()
			attachmentExec(t, operator, `CREATE TRIGGER refuse_close_audit BEFORE INSERT ON `+relationName+`
				FOR EACH ROW EXECUTE FUNCTION refuse_close_audit()`)
			t.Cleanup(func() {
				if _, err := operator.Exec(context.Background(), `DROP TRIGGER refuse_close_audit ON `+relationName); err != nil {
					t.Error(err)
				}
			})
			result, err := reader.ChangeIssueLifecycle(t.Context(), "author", draft)
			var fault *pgconn.PgError
			if !errors.As(err, &fault) || fault.Code != "P0001" || fault.Message != "fixture refused close "+relation || result.ProjectID != "" {
				t.Fatalf("Close at injected %s failure = %+v, %v", relation, result, err)
			}
			if after := reopenAuditSnapshot(t, operator); !maps.Equal(after, before) {
				t.Fatalf("late failure at %s changed prior data, activity, events or delivery input", relation)
			}
		})
	}

	result, err := reader.ChangeIssueLifecycle(ctx, "author", draft)
	if err != nil || result.ProjectID != attachmentProject || result.Revision != 2 || result.Transition.Status != 90 || result.Transition.Resolution != 40 || fieldReads != 4 {
		t.Fatalf("reporter Close with omitted resolution = %+v, %v, field checks %d", result, err, fieldReads)
	}
	committedAt := reopenAuditAssertState(t, operator, "closed", 90, "unable-to-reproduce", 40, 2)
	if !committedAt.After(beforeTime) {
		t.Fatalf("Close timestamp %v did not follow prior timestamp %v", committedAt, beforeTime)
	}
	var fact bool
	err = operator.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(event.id<>event.change_id AND event.project_id=$2
		AND event.event_kind='issue_closed' AND event.actor_id='author' AND change.actor_id='author' AND change.revision=2
		AND event.occurred_at=$3 AND change.occurred_at=$3 AND history.created_at=$3 AND history.actor_id='author'
		AND history.event_type='issue_closed' AND (
			SELECT count(*)=1 AND bool_and(field_key='status' AND previous_value=to_jsonb('resolved'::text) AND edited_value=to_jsonb('closed'::text))
			FROM issue_change_fields fields WHERE fields.change_id=change.id
		)) FROM issue_lifecycle_events event
		JOIN issue_changes change ON change.id=event.change_id AND change.issue_id=event.issue_id
		JOIN issue_history history ON history.issue_id=event.issue_id
		WHERE event.issue_id=$1`, attachmentIssue, attachmentProject, committedAt).Scan(&fact)
	if err != nil || !fact {
		t.Fatalf("exact Close field change, actor, history and private event should agree: %t, %v", fact, err)
	}
	var blocked *pgconn.PgError
	if _, err := runtime.Exec(ctx, `SELECT id,change_id FROM issue_lifecycle_events`); !errors.As(err, &blocked) || blocked.Code != "42501" {
		t.Fatalf("private lifecycle event became visible under runtime role: %v", err)
	}
	visible, err := reader.ReadIssue(ctx, "author", attachmentIssue)
	if err != nil || visible.Status != "closed" || visible.Resolution != "unable-to-reproduce" || len(visible.History) != 1 {
		t.Fatalf("authorized issue projection after Close = %+v, %v", visible, err)
	}
	publicJSON, err := json.Marshal(visible.History)
	if err != nil {
		t.Fatal(err)
	}
	var publicActivity []map[string]string
	if err := json.Unmarshal(publicJSON, &publicActivity); err != nil {
		t.Fatal(err)
	}
	wantActivity := map[string]string{"type": "issue_closed", "actor": "Reporter alias", "occurred_at": committedAt.UTC().Format(time.RFC3339Nano)}
	if len(publicActivity) != 1 || !maps.Equal(publicActivity[0], wantActivity) {
		t.Fatalf("ordinary Close activity exposed fields other than public metadata: %s", publicJSON)
	}
	committed := reopenAuditSnapshot(t, operator)
	if len(committed) != len(before) {
		t.Fatal("Close changed the schema instead of only updating its scoped tables")
	}
	var changed []string
	for _, relation := range slices.Sorted(maps.Keys(committed)) {
		if before[relation] != committed[relation] {
			changed = append(changed, relation)
		}
	}
	if !slices.Equal(changed, []string{"issue_change_fields", "issue_changes", "issue_history", "issue_lifecycle_events", "issues"}) {
		t.Fatalf("Close changed unexpected persisted inputs: %v", changed)
	}
}
