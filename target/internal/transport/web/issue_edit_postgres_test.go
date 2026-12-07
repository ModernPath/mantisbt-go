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
	result, err = reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 2, Summary: &summary, Description: &why})
	if err != nil || result.Revision != 3 {
		t.Fatalf("issue edit = %+v, %v", result, err)
	}
	var preceding, edited, provenance string
	var earlierActor *string
	err = db.admin.QueryRow(ctx, `SELECT earlier.body, latest.body, earlier.provenance, earlier.actor_id
		FROM issue_field_revisions earlier JOIN issue_field_revisions latest USING(issue_id,field_key)
		WHERE earlier.issue_id=$1 AND earlier.field_key='description' AND earlier.version=1 AND latest.version=2`, issue).Scan(&preceding, &edited, &provenance, &earlierActor)
	if err != nil || preceding != "Fixture description" || edited != why || provenance != "earliest_available" || earlierActor != nil {
		t.Fatalf("protected history = %q %q %q %v %v", preceding, edited, provenance, earlierActor, err)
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
	if err != nil || timestampAfter != timestampBefore || priority != 30 || eventsAfterNoop != 2 {
		t.Fatalf("unchanged or refused patch altered state: %q %q priority=%d events=%d err=%v", timestampBefore, timestampAfter, priority, eventsAfterNoop, err)
	}

	_, err = db.pool.Exec(ctx, `SELECT body FROM issue_field_revisions`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("runtime direct protected history query = %v", err)
	}

	db.exec(t, `CREATE FUNCTION refuse_issue_edit_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture issue activity fault'; END; $$;
		CREATE TRIGGER refuse_issue_edit_activity BEFORE INSERT ON issue_history
		FOR EACH ROW EXECUTE FUNCTION refuse_issue_edit_activity()`)
	bad := "should roll back"
	_, err = reader.EditIssue(ctx, firstActor, issues.IssueEditDraft{IssueID: issue, Revision: 3, Description: &bad})
	if err == nil {
		t.Fatal("issue edit succeeded through injected history fault")
	}
	var revision int64
	var previousDescription string
	var storedRevisions, activity int
	err = db.admin.QueryRow(ctx, `SELECT write_revision,description,
		(SELECT count(*) FROM issue_field_revisions WHERE issue_id=i.id),
		(SELECT count(*) FROM issue_history WHERE issue_id=i.id) FROM issues i WHERE id=$1`, issue).
		Scan(&revision, &previousDescription, &storedRevisions, &activity)
	if err != nil || revision != 3 || previousDescription != why || storedRevisions != 2 || activity != 2 {
		t.Fatalf("fault left partial state = %d %q %d %d %v", revision, previousDescription, storedRevisions, activity, err)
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
