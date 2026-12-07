package web

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueEditPostgresProtectedHistoryAndAssignment(t *testing.T) {
	db, issue := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)`, pilotProject, secondActor)
	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_issue_write_policies (project_id,update_threshold,assign_threshold) VALUES ($1,70,55)`, pilotProject)
	db.exec(t, `UPDATE issues SET legacy_status=10 WHERE id=$1`, issue)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	ctx := context.Background()
	why := "Revised issue detail"
	summary := "Revised summary"
	assignee := secondActor
	if _, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 1, Summary: &summary, Assignee: &assignee}); !errors.Is(err, issues.ErrIssueEditForbidden) {
		t.Fatalf("combined edit with assignment-only authority = %v", err)
	}
	result, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 1, Assignee: &assignee})
	if err != nil || result.Revision != 2 {
		t.Fatalf("independent assignment = %+v, %v", result, err)
	}
	var status, handler string
	var legacyStatus int
	if err := db.admin.QueryRow(ctx, `SELECT status,legacy_status,assignee_id FROM issues WHERE id=$1`, issue).Scan(&status, &legacyStatus, &handler); err != nil || status != "in-progress" || legacyStatus != 50 || handler != secondActor {
		t.Fatalf("assignment storage = %q %d %q %v", status, legacyStatus, handler, err)
	}
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	if _, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 1, Summary: &summary}); !errors.Is(err, issues.ErrIssueEditStale) {
		t.Fatalf("stale workspace edit = %v", err)
	}
	steps, additional, editedPriority := "Revised steps", "Revised additional information", 40
	result, err = reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{
		IssueID: issue, Revision: 2, Summary: &summary, Priority: &editedPriority,
		Description: &why, Steps: &steps, Additional: &additional,
	})
	if err != nil || result.Revision != 3 {
		t.Fatalf("issue edit = %+v, %v", result, err)
	}
	var retainedBodies, typedFields int
	err = db.admin.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM issue_field_revisions first
		 JOIN issue_field_revisions latest USING(issue_id,field_key)
		 JOIN issue_changes change ON change.id=latest.change_id
		 WHERE first.issue_id=$1 AND first.version=1 AND first.provenance='earliest_available'
		 AND first.actor_id IS NULL AND first.occurred_at IS NULL
		 AND latest.version=2 AND latest.provenance='edit' AND latest.actor_id=$2
		 AND latest.occurred_at=change.occurred_at AND change.revision=3
		 AND ((first.field_key='description' AND first.body='Fixture description' AND latest.body=$3)
		   OR (first.field_key='steps_to_reproduce' AND first.body='Fixture steps' AND latest.body=$4)
		   OR (first.field_key='additional_information' AND first.body='Fixture information' AND latest.body=$5))),
		(SELECT count(*) FROM issue_changes change JOIN issue_change_fields fields ON fields.change_id=change.id
		 WHERE change.issue_id=$1 AND change.actor_id=$2 AND change.revision=3
		 AND ((fields.field_key='summary' AND fields.previous_value=to_jsonb('Queue issue 801'::text)
		   AND fields.edited_value=to_jsonb($6::text))
		   OR (fields.field_key='priority' AND fields.previous_value='30'::jsonb AND fields.edited_value='40'::jsonb)))`,
		issue, firstActor, why, steps, additional, summary).Scan(&retainedBodies, &typedFields)
	if err != nil || retainedBodies != 3 || typedFields != 2 {
		t.Fatalf("protected text and typed fields: bodies=%d fields=%d err=%v", retainedBodies, typedFields, err)
	}
	var timestampBefore, timestampAfter string
	if err := db.admin.QueryRow(ctx, `SELECT updated_at::text FROM issues WHERE id=$1`, issue).Scan(&timestampBefore); err != nil {
		t.Fatal(err)
	}
	unchanged, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 3, Summary: &summary})
	if err != nil || unchanged.Revision != 3 {
		t.Fatalf("unchanged patch advanced revision or failed: %+v %v", unchanged, err)
	}
	invalidPriority := 999
	if _, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 3, Priority: &invalidPriority}); !errors.Is(err, issues.ErrInvalidIssueEdit) {
		t.Fatalf("unsupported priority = %v", err)
	}
	var eventsAfterNoop, priority int
	err = db.admin.QueryRow(ctx, `SELECT updated_at::text, priority,
		(SELECT count(*) FROM issue_history WHERE issue_id=i.id) FROM issues i WHERE id=$1`, issue).
		Scan(&timestampAfter, &priority, &eventsAfterNoop)
	if err != nil || timestampAfter != timestampBefore || priority != editedPriority || eventsAfterNoop != 2 {
		t.Fatalf("unchanged or refused patch altered state: %q %q priority=%d events=%d err=%v", timestampBefore, timestampAfter, priority, eventsAfterNoop, err)
	}

	_, err = db.pool.Exec(ctx, `SELECT body FROM issue_field_revisions`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("runtime direct protected history query = %v", err)
	}

	db.exec(t, `CREATE FUNCTION refuse_issue_edit_history() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture issue history fault'; END; $$`)
	for _, table := range []string{"issue_field_revisions", "issue_history"} {
		t.Run(table, func(t *testing.T) {
			db.exec(t, "CREATE TRIGGER refuse_issue_edit_history BEFORE INSERT ON "+table+
				" FOR EACH ROW EXECUTE FUNCTION refuse_issue_edit_history()")
			t.Cleanup(func() { db.exec(t, "DROP TRIGGER refuse_issue_edit_history ON "+table) })
			bad := "should roll back"
			_, err := reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{
				IssueID: issue, Revision: 3, Summary: &bad, Description: &bad,
			})
			if !errors.As(err, &pgErr) || pgErr.Message != "fixture issue history fault" {
				t.Fatalf("issue edit did not hit the injected %s fault: %v", table, err)
			}
			var revision int64
			var savedSummary, savedDescription, savedTime string
			var storedRevisions, activity, changes, changeFields int
			err = db.admin.QueryRow(ctx, `SELECT write_revision,summary,description,updated_at::text,
				(SELECT count(*) FROM issue_field_revisions WHERE issue_id=i.id),
				(SELECT count(*) FROM issue_history WHERE issue_id=i.id),
				(SELECT count(*) FROM issue_changes WHERE issue_id=i.id),
				(SELECT count(*) FROM issue_changes change JOIN issue_change_fields fields ON change.id=fields.change_id
				 WHERE change.issue_id=i.id) FROM issues i WHERE id=$1`, issue).
				Scan(&revision, &savedSummary, &savedDescription, &savedTime, &storedRevisions, &activity, &changes, &changeFields)
			if err != nil || revision != 3 || savedSummary != summary || savedDescription != why || savedTime != timestampBefore ||
				storedRevisions != 6 || activity != 2 || changes != 2 || changeFields != 4 {
				t.Fatalf("fault left partial state = %d %q %q %q %d %d %d %d %v",
					revision, savedSummary, savedDescription, savedTime, storedRevisions, activity, changes, changeFields, err)
			}
		})
	}
}

func TestIssueInspectorUsesImportedWorkflowIdentity(t *testing.T) {
	db, issue := noteFixture(t)
	db.exec(t, `UPDATE issues SET legacy_status=20, legacy_resolution=30 WHERE id=$1`, issue)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	detail, err := reader.ReadIssue(context.Background(), firstActor, issue)
	if err != nil || detail.Status != "feedback" || detail.Resolution != "reopened" {
		t.Fatalf("Inspector workflow identity = %q %q, err=%v", detail.Status, detail.Resolution, err)
	}
}

type issueSnapshotProfiles struct {
	issues.ProfileReader
	afterIssueRead func()
}

func (p *issueSnapshotProfiles) Username(actor string) (string, bool) {
	if p.afterIssueRead != nil {
		afterRead := p.afterIssueRead
		p.afterIssueRead = nil
		afterRead()
	}
	return p.ProfileReader.Username(actor)
}

// TestCase ddac91db-8c10-4165-bd14-b29f3b6ea67b.
func TestIssueInspectorEditAndActivityShareSnapshot(t *testing.T) {
	verifyIssueInspectorEditSnapshot(t)
}

func verifyIssueInspectorEditSnapshot(t *testing.T) {
	t.Helper()
	db, issueID := noteFixture(t)
	db.exec(t, "GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, "INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55)", pilotProject, secondActor)
	projectStore := projectpostgres.New(db.pool)
	identityProfiles := app.IssueProfiles{Identity: db.server.sessions}
	writer := issuepostgres.NewIssueReader(db.pool, projectStore, identityProfiles)
	ctx := context.Background()
	profiles := &issueSnapshotProfiles{ProfileReader: identityProfiles}
	reader := issuepostgres.NewIssueReader(db.pool, projectStore, profiles)
	initial, err := reader.ReadIssue(ctx, firstActor, issueID)
	if err != nil || initial.Edit == nil || !initial.Edit.CanEdit || !initial.Edit.CanAssign {
		t.Fatalf("read initial editable snapshot: %+v, %v", initial.Edit, err)
	}

	summary, priority, assignee := "Concurrent summary", 40, secondActor
	committed := false
	profiles.afterIssueRead = func() {
		// The Inspector has read the issue row and has yet to query its activity.
		result, err := writer.EditIssue(ctx, firstActor, issues.IssueEditDraft{
			IssueID: issueID, Revision: initial.Edit.Revision,
			Summary: &summary, Priority: &priority, Assignee: &assignee,
		})
		if err != nil || result.Revision != initial.Edit.Revision+1 {
			t.Fatalf("interleaved edit failed: %+v, %v", result, err)
		}
		committed = true
	}
	before, err := reader.ReadIssue(ctx, firstActor, issueID)
	if err != nil || !committed || before.Edit == nil || before.Summary != initial.Summary ||
		before.Edit.Revision != initial.Edit.Revision || before.Edit.Priority != initial.Edit.Priority ||
		before.Edit.Assignee != initial.Edit.Assignee || len(before.History) != len(initial.History) {
		t.Fatalf("Inspector mixed precommit issue state and activity: %+v, %v", before, err)
	}
	after, err := reader.ReadIssue(ctx, firstActor, issueID)
	if err != nil || after.Edit == nil || after.Summary != summary || after.Edit.Priority != priority ||
		after.Edit.Assignee != assignee || after.Edit.Revision != initial.Edit.Revision+1 ||
		len(after.History) != len(initial.History)+1 {
		t.Fatalf("Inspector did not switch to the committed issue and activity: %+v, %v", after, err)
	}
	event := after.History[len(after.History)-1]
	if event.Type != "issue_edited" || event.OccurredAt == nil {
		t.Fatalf("committed edit activity = %+v", event)
	}
}
