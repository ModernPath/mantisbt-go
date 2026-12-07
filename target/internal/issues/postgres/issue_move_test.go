package postgres

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const (
	moveTargetProject  = "94430000-0000-4000-8000-000000000001"
	moveTargetCategory = "94430000-0000-4000-8000-000000000002"
)

// The fixture provides explicit guarded metadata on the real transaction. The
// production Projects reader does not implement this port yet.
type issueMoveFixturePolicies struct {
	*projectpostgres.Reader
	verifyFields bool
}

func (p issueMoveFixturePolicies) IssueMoveThreshold(context.Context, projects.Query, string) (projects.Role, error) {
	return projects.Developer, nil
}

func (p issueMoveFixturePolicies) IssueMoveDestination(ctx context.Context, tx projects.Query, actor string, scope issues.IssueMoveScope) (issues.IssueMoveDestination, error) {
	if _, ok := tx.(pgx.Tx); !ok {
		return issues.IssueMoveDestination{}, errors.New("fixture move policy requires the active PostgreSQL transaction")
	}
	if _, err := p.LookupIn(ctx, tx, actor, scope.DestinationProjectID); err != nil {
		return issues.IssueMoveDestination{}, err
	}
	access, err := p.ReadAccess(ctx, tx, actor, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	if len(access) != 1 || access[0].Role == nil || *access[0].Role < projects.Reporter {
		return issues.IssueMoveDestination{}, projects.ErrUnavailable
	}
	workflow, err := p.IssueWritePolicy(ctx, tx, scope.DestinationProjectID)
	if err != nil {
		return issues.IssueMoveDestination{}, err
	}
	var mappedCategory string
	if err := tx.QueryRow(ctx, `SELECT destination.id::text FROM project_categories destination
		JOIN project_categories source ON source.id=$1::uuid AND source.project_id=$2::uuid AND source.name=destination.name
		WHERE destination.project_id=$3::uuid AND destination.enabled`,
		scope.Current.CategoryID, scope.SourceProjectID, scope.DestinationProjectID).Scan(&mappedCategory); err != nil {
		return issues.IssueMoveDestination{}, err
	}
	metadata := issues.IssueMoveDestination{
		Category:       issues.IssueMoveCategory{SourceEligibility: issues.IssueMoveCategoryIneligible, SameName: []string{mappedCategory}},
		Workflow:       workflow,
		FieldsVerified: p.verifyFields,
	}
	if len(scope.Current.Fields) == 1 && scope.Current.Fields[0].ID == 501 && scope.Current.Fields[0].Text != nil {
		metadata.Fields = []issues.IssueMoveFieldMapping{{
			SourceID: 501, Destination: issues.IssueMoveField{ID: 509, Text: scope.Current.Fields[0].Text},
		}}
	}
	return metadata, nil
}

func prepareIssueMoveFixture(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool, *issueMoveFixturePolicies) {
	t.Helper()
	operator := attachmentTestPool(t)
	attachmentExec(t, operator, `INSERT INTO projects(id,name,enabled,is_public) VALUES ($1,'Move destination',true,false)`, moveTargetProject)
	attachmentExec(t, operator, `INSERT INTO project_categories (id,project_id,name,enabled)
		VALUES ($1,$1,'Web application',true),($2,$3,'Web application',true)`, attachmentProject, moveTargetCategory, moveTargetProject)
	attachmentExec(t, operator, `INSERT INTO project_members (project_id,actor_id,role_level)
		VALUES ($1,'maintainer',55),($1,'former-source',25),($2,'maintainer',55)`, attachmentProject, moveTargetProject)
	attachmentExec(t, operator, `UPDATE projects SET is_public=false WHERE id=$1`, attachmentProject)
	attachmentExec(t, operator, `INSERT INTO issue_custom_filter_fields (project_id,legacy_field_id,kind)
		VALUES ($1,501,'text'),($2,509,'text')`, attachmentProject, moveTargetProject)
	attachmentExec(t, operator, `INSERT INTO issue_custom_filter_values (issue_id,legacy_field_id,value)
		VALUES ($1,501,'migration tag')`, attachmentIssue)
	attachmentExec(t, operator, `INSERT INTO issue_monitors(issue_id,actor_id) VALUES ($1,'former-source')`, attachmentIssue)
	attachmentExec(t, operator, `INSERT INTO workspace_filter_policies (scope,private_note_threshold) VALUES ($1,25)`, attachmentProject)
	attachmentExec(t, operator, `UPDATE issue_notes SET visibility='private' WHERE id=$1`, attachmentNote)
	attachmentExec(t, operator, insertAttachmentFixture, noteAttachment, attachmentIssue, attachmentNote, []byte{0, 3, 0xff})
	_, runtime := lifecycleTestReader(t, operator)
	role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
	attachmentExec(t, operator, `GRANT UPDATE (project_id,category_id,version,fixed_in_version,target_version) ON issues TO `+role)
	attachmentExec(t, operator, `GRANT SELECT ON project_categories,issue_custom_filter_values,issue_relationship_projection,issue_note_policies,issue_notes TO `+role)
	attachmentExec(t, operator, `GRANT SELECT ON issue_attachments,workspace_filter_policies TO `+role)
	attachmentExec(t, operator, `GRANT INSERT,DELETE ON issue_custom_filter_values TO `+role)
	attachmentExec(t, operator, `GRANT INSERT (issue_id,author_id,note,visibility,created_at) ON issue_notes TO `+role)
	attachmentExec(t, operator, `GRANT INSERT ON issue_note_activity TO `+role)
	attachmentExec(t, operator, `GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO `+role)
	attachmentExec(t, operator, `GRANT EXECUTE ON FUNCTION append_issue_move_event(uuid,bigint,uuid,uuid) TO `+role)
	return operator, runtime, &issueMoveFixturePolicies{Reader: projectpostgres.New(runtime), verifyFields: true}
}

func issueMoveSnapshot(t *testing.T, operator *pgxpool.Pool) string {
	t.Helper()
	var state string
	err := operator.QueryRow(t.Context(), `SELECT jsonb_build_array(
		(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
		(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.issue_id,f.legacy_field_id) FROM issue_custom_filter_values f),
		(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM issue_notes n),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_attachments a),
		(SELECT jsonb_agg(to_jsonb(m) ORDER BY m.issue_id,m.actor_id) FROM issue_monitors m),
		(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
		(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_note_activity h),
		(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c),
		(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f),
		(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_move_events e)
	)::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestIssueMovePostgresCommitsMappingAndNoteAtomically(t *testing.T) {
	operator, runtime, policy := prepareIssueMoveFixture(t)
	reader := NewIssueReader(runtime, policy, nil)
	text := " Move confirmation "
	draft := issues.IssueMoveDraft{IssueID: attachmentIssue, DestinationID: moveTargetProject, Revision: 1, Note: &text}
	plain := NewIssueReader(runtime, projectpostgres.New(runtime), nil)
	initial := issueMoveSnapshot(t, operator)
	oldFile, err := reader.ReadAttachment(t.Context(), "former-source", attachmentIssue, noteAttachment)
	if err != nil || !bytes.Equal(oldFile.Bytes, []byte{0, 3, 0xff}) {
		t.Fatalf("former source audience did not read the initial private-note file: %v", err)
	}
	if receipt, err := plain.MoveIssue(t.Context(), "maintainer", draft); receipt != (issues.IssueMoveResult{}) ||
		!errors.Is(err, issues.ErrIssueMoveUnavailable) || issueMoveSnapshot(t, operator) != initial {
		t.Fatalf("missing production capability = %+v, %v", receipt, err)
	}
	refuse := func(actor string, draft issues.IssueMoveDraft, want error) {
		t.Helper()
		before := issueMoveSnapshot(t, operator)
		if receipt, err := reader.MoveIssue(t.Context(), actor, draft); receipt != (issues.IssueMoveResult{}) ||
			!errors.Is(err, want) || issueMoveSnapshot(t, operator) != before {
			t.Fatalf("move refusal = %+v, %v, want %v and unchanged state", receipt, err, want)
		}
	}
	refuse("outsider", draft, issues.ErrIssueUnavailable)
	refuse("former-source", draft, issues.ErrIssueMoveForbidden)
	stale := draft
	stale.Revision++
	refuse("maintainer", stale, issues.ErrIssueMoveStale)
	same := draft
	same.DestinationID = attachmentProject
	refuse("maintainer", same, issues.ErrInvalidIssueMove)
	blank := "  "
	invalidNote := draft
	invalidNote.Note = &blank
	refuse("maintainer", invalidNote, issues.ErrInvalidNote)
	attachmentExec(t, operator, `UPDATE projects SET enabled=false WHERE id=$1`, moveTargetProject)
	refuse("maintainer", draft, issues.ErrIssueMoveForbidden)
	attachmentExec(t, operator, `UPDATE projects SET enabled=true WHERE id=$1`, moveTargetProject)
	policy.verifyFields = false
	refuse("maintainer", draft, issues.ErrIssueMoveMapping)
	policy.verifyFields = true
	attachmentExec(t, operator, `UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1`, attachmentIssue)
	refuse("maintainer", draft, issues.ErrIssueMoveForbidden)
	attachmentExec(t, operator, `UPDATE issues SET status='new',legacy_status=NULL WHERE id=$1`, attachmentIssue)

	attachmentExec(t, operator, `CREATE FUNCTION refuse_fixture_move() RETURNS trigger LANGUAGE plpgsql
		AS $$ BEGIN RAISE EXCEPTION 'fixture late move event failure'; END; $$;
		CREATE TRIGGER refuse_fixture_move BEFORE INSERT ON issue_move_events FOR EACH ROW EXECUTE FUNCTION refuse_fixture_move()`)
	prior := issueMoveSnapshot(t, operator)
	receipt, err := reader.MoveIssue(t.Context(), "maintainer", draft)
	var pgErr *pgconn.PgError
	if receipt != (issues.IssueMoveResult{}) || !errors.As(err, &pgErr) || pgErr.Message != "fixture late move event failure" ||
		issueMoveSnapshot(t, operator) != prior {
		t.Fatalf("late event failure did not roll back move: %+v, %v", receipt, err)
	}
	attachmentExec(t, operator, `DROP TRIGGER refuse_fixture_move ON issue_move_events`)
	receipt, err = reader.MoveIssue(t.Context(), "maintainer", draft)
	if err != nil || receipt != (issues.IssueMoveResult{IssueID: attachmentIssue, ProjectID: moveTargetProject, Revision: 2}) {
		t.Fatalf("successful move = %+v, %v", receipt, err)
	}
	var properlyMoved bool
	err = operator.QueryRow(t.Context(), `SELECT i.project_id=$2 AND i.category_id=$3 AND i.status='new' AND i.legacy_status=10
		AND i.resolution='open' AND i.legacy_resolution=10 AND i.write_revision=2
		AND (SELECT count(*) FROM issue_custom_filter_values WHERE issue_id=i.id)=1
		AND EXISTS (SELECT 1 FROM issue_custom_filter_values WHERE issue_id=i.id AND legacy_field_id=509 AND value='migration tag')
		AND EXISTS (SELECT 1 FROM issue_monitors WHERE issue_id=i.id AND actor_id='former-source')
		AND EXISTS (SELECT 1 FROM issue_notes WHERE issue_id=i.id AND id=$4 AND note='A public note' AND visibility='private')
		AND EXISTS (SELECT 1 FROM issue_attachments WHERE issue_id=i.id AND note_id=$4 AND id=$5 AND bytes=decode('0003ff','hex'))
		AND EXISTS (
			SELECT 1 FROM issue_move_events e JOIN issue_notes n ON n.id=e.note_id
			JOIN issue_change_fields f ON f.change_id=e.change_id AND f.field_key='project'
			WHERE e.issue_id=i.id AND e.source_project_id=$6 AND e.destination_project_id=$2
				AND e.actor_id='maintainer' AND e.occurred_at=i.updated_at
				AND n.note='Move confirmation' AND n.author_id=e.actor_id AND n.created_at=e.occurred_at
				AND f.previous_value=to_jsonb(e.source_project_id) AND f.edited_value=to_jsonb(e.destination_project_id)
		) FROM issues i WHERE i.id=$1`, attachmentIssue, moveTargetProject, moveTargetCategory, attachmentNote,
		noteAttachment, attachmentProject).Scan(&properlyMoved)
	if err != nil || !properlyMoved {
		t.Fatalf("move readback did not preserve ownership mappings and related state: %v", err)
	}
	if oldFile, err := reader.ReadAttachment(t.Context(), "former-source", attachmentIssue, noteAttachment); !errors.Is(err, issues.ErrAttachmentUnavailable) || oldFile.Bytes != nil {
		t.Fatalf("former source audience retained file access: %+v, %v", oldFile, err)
	}
	if newFile, err := reader.ReadAttachment(t.Context(), "maintainer", attachmentIssue, noteAttachment); err != nil || !bytes.Equal(newFile.Bytes, []byte{0, 3, 0xff}) {
		t.Fatalf("destination audience did not retain verified file content: %v", err)
	}
	if _, err := runtime.Exec(t.Context(), `SELECT source_project_id FROM issue_move_events`); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("runtime can read protected move events: %v", err)
	}
}

func TestIssueMovePostgresWithholdsUnreadableDestinationReceipt(t *testing.T) {
	operator, runtime, policy := prepareIssueMoveFixture(t)
	attachmentExec(t, operator, `INSERT INTO project_issue_read_policies (project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($1,25,70,0,'none'),($2,25,25,0,'none')`, moveTargetProject, attachmentProject)
	attachmentExec(t, operator, `UPDATE issues SET visibility='private' WHERE id=$1`, attachmentIssue)
	reader := NewIssueReader(runtime, policy, nil)
	draft := issues.IssueMoveDraft{IssueID: attachmentIssue, DestinationID: moveTargetProject, Revision: 1}
	note := "Should not be accepted without destination read"
	draft.Note = &note
	before := issueMoveSnapshot(t, operator)
	if receipt, err := reader.MoveIssue(t.Context(), "maintainer", draft); receipt != (issues.IssueMoveResult{}) ||
		!errors.Is(err, issues.ErrNoteForbidden) || issueMoveSnapshot(t, operator) != before {
		t.Fatalf("destination note safety = %+v, %v", receipt, err)
	}
	draft.Note = nil
	if receipt, err := reader.MoveIssue(t.Context(), "maintainer", draft); receipt != (issues.IssueMoveResult{}) || err != nil {
		t.Fatalf("authorized move must acknowledge without destination metadata: %+v, %v", receipt, err)
	}
	var owner string
	err := operator.QueryRow(t.Context(), `SELECT project_id::text FROM issues WHERE id=$1`, attachmentIssue).Scan(&owner)
	if err != nil || owner != moveTargetProject {
		t.Fatalf("acknowledged move owner = %q, %v", owner, err)
	}
}
