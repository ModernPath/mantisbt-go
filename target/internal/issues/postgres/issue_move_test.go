package postgres

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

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
		(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM issue_relationships r),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_relationship_activity a),
		(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
		(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_note_activity h),
		(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c),
		(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f),
		(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_move_events e),
		(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e)
	)::text`).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// TestCase 836102df-3aa9-4099-9dc8-84e33c230fa6.
func TestIssueMovePostgresCommitsMappingAndNoteAtomically(t *testing.T) {
	operator, runtime, policy := prepareIssueMoveFixture(t)
	reader := NewIssueReader(runtime, policy, nil)
	text := " Move confirmation "
	draft := issues.IssueMoveDraft{IssueID: attachmentIssue, DestinationID: moveTargetProject, Revision: 1, Note: &text}
	attachmentExec(t, operator, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
		VALUES ($1,$2,1)`, attachmentIssue, otherAttachmentIssue)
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
		AS $$ BEGIN RAISE EXCEPTION 'fixture late move failure %', TG_TABLE_NAME; END; $$`)
	var pgErr *pgconn.PgError
	for _, relation := range []string{"issue_note_activity", "issue_change_fields", "issue_move_events"} {
		t.Run(relation, func(t *testing.T) {
			attachmentExec(t, operator, "CREATE TRIGGER refuse_fixture_move BEFORE INSERT ON "+relation+
				" FOR EACH ROW EXECUTE FUNCTION refuse_fixture_move()")
			defer attachmentExec(t, operator, "DROP TRIGGER refuse_fixture_move ON "+relation)
			prior := issueMoveSnapshot(t, operator)
			receipt, err := reader.MoveIssue(t.Context(), "maintainer", draft)
			var fault *pgconn.PgError
			if receipt != (issues.IssueMoveResult{}) || !errors.As(err, &fault) || fault.Message != "fixture late move failure "+relation ||
				issueMoveSnapshot(t, operator) != prior {
				t.Fatalf("late failure on %s did not roll back move: %+v, %v", relation, receipt, err)
			}
		})
	}
	receipt, err := reader.MoveIssue(t.Context(), "maintainer", draft)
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
		AND EXISTS (SELECT 1 FROM issue_relationships
			WHERE source_issue_id=i.id AND target_issue_id=$7 AND relationship_type=1 AND version=1)
		AND (SELECT count(*) FROM issue_move_events WHERE issue_id=i.id)=1
		AND NOT EXISTS (SELECT 1 FROM issue_lifecycle_events WHERE issue_id=i.id)
		AND EXISTS (
			SELECT 1 FROM issue_move_events e JOIN issue_notes n ON n.id=e.note_id
			JOIN issue_change_fields f ON f.change_id=e.change_id AND f.field_key='project'
			WHERE e.issue_id=i.id AND e.source_project_id=$6 AND e.destination_project_id=$2
				AND e.actor_id='maintainer' AND e.occurred_at=i.updated_at
				AND n.note='Move confirmation' AND n.author_id=e.actor_id AND n.created_at=e.occurred_at
				AND f.previous_value=to_jsonb(e.source_project_id) AND f.edited_value=to_jsonb(e.destination_project_id)
		) FROM issues i WHERE i.id=$1`, attachmentIssue, moveTargetProject, moveTargetCategory, attachmentNote,
		noteAttachment, attachmentProject, otherAttachmentIssue).Scan(&properlyMoved)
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

type concurrentMovePolicies struct {
	*issueMoveFixturePolicies
	beforeMove, beforeResolve func(context.Context, projects.Query) error
}

func (p concurrentMovePolicies) IssueMoveDestination(ctx context.Context, tx projects.Query, actor string, scope issues.IssueMoveScope) (issues.IssueMoveDestination, error) {
	if p.beforeMove != nil {
		if err := p.beforeMove(ctx, tx); err != nil {
			return issues.IssueMoveDestination{}, err
		}
	}
	return p.issueMoveFixturePolicies.IssueMoveDestination(ctx, tx, actor, scope)
}

func (p concurrentMovePolicies) CheckLifecycleFields(ctx context.Context, tx projects.Query, _, _, _ string, _ projects.LifecycleFieldAction) (projects.LifecycleFieldDecision, error) {
	if p.beforeResolve != nil {
		if err := p.beforeResolve(ctx, tx); err != nil {
			return projects.LifecycleFieldsUnverified, err
		}
	}
	return projects.LifecycleFieldsAllowed, nil
}

// TestCase 836102df-3aa9-4099-9dc8-84e33c230fa6.
func TestIssueMovePostgresSerializesChildOwnershipAgainstResolve(t *testing.T) {
	for _, tc := range []struct {
		name, parent, child  string
		rawKind, childStatus int
		moveFirst            bool
	}{
		{"move first", otherAttachmentIssue, attachmentIssue, 3, 50, true},
		{"resolve first", attachmentIssue, otherAttachmentIssue, 2, 80, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operator, runtime, metadata := prepareIssueMoveFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			attachmentExec(t, operator, `INSERT INTO issue_relationships(source_issue_id,target_issue_id,relationship_type)
				VALUES ($1,$2,$3)`, attachmentIssue, otherAttachmentIssue, tc.rawKind)
			childStatus := "in-progress"
			if tc.moveFirst {
				// Status 50 only passes the child threshold in its new owner.
				attachmentExec(t, operator, `INSERT INTO project_issue_write_policies(project_id,lifecycle)
					VALUES ($1,'{"resolved_status":50}')`, moveTargetProject)
			} else {
				childStatus = "resolved"
				attachmentExec(t, operator, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id='maintainer'`,
					attachmentProject)
			}
			attachmentExec(t, operator, `UPDATE issues SET status=$2,legacy_status=$3 WHERE id=$1`,
				tc.child, childStatus, tc.childStatus)
			reached := make(chan int32, 1)
			proceed := make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			defer release()
			pauseUnderGuard := func(ctx context.Context, tx projects.Query) error {
				var backend int32
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&backend); err != nil {
					return err
				}
				reached <- backend
				select {
				case <-proceed:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			policies := concurrentMovePolicies{issueMoveFixturePolicies: metadata}
			if tc.moveFirst {
				policies.beforeMove = pauseUnderGuard
			} else {
				policies.beforeResolve = pauseUnderGuard
				policies.beforeMove = func(ctx context.Context, tx projects.Query) error {
					var status int
					var revision int64
					if err := tx.QueryRow(ctx, `SELECT legacy_status,write_revision FROM issues WHERE id=$1`,
						tc.parent).Scan(&status, &revision); err != nil {
						return err
					}
					if status != 80 || revision != 2 {
						return errors.New("move did not observe the winning parent transition")
					}
					return nil
				}
			}
			reader := NewIssueReader(runtime, policies, nil)
			move := func(result chan<- error) {
				_, err := reader.MoveIssue(ctx, "maintainer", issues.IssueMoveDraft{
					IssueID: tc.child, DestinationID: moveTargetProject, Revision: 1,
				})
				result <- err
			}
			resolve := func(result chan<- error) {
				_, err := reader.ChangeIssueLifecycle(ctx, "maintainer", dependencyResolveDraft(tc.parent))
				result <- err
			}
			moved, resolved := make(chan error, 1), make(chan error, 1)
			if tc.moveFirst {
				go move(moved)
			} else {
				go resolve(resolved)
			}
			var blocker int32
			select {
			case blocker = <-reached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.moveFirst {
				go resolve(resolved)
			} else {
				go move(moved)
			}
			waitForLifecycleBlock(t, ctx, operator, blocker, "SELECT id::text FROM issues WHERE id=ANY%")
			release()
			for _, done := range []chan error{moved, resolved} {
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			var moveBeforeResolve bool
			err := operator.QueryRow(ctx, `SELECT m.occurred_at < r.occurred_at FROM issue_move_events m
				CROSS JOIN issue_lifecycle_events r WHERE m.issue_id=$1 AND r.issue_id=$2 AND r.event_kind='issue_resolved'`,
				tc.child, tc.parent).Scan(&moveBeforeResolve)
			if err != nil || moveBeforeResolve != tc.moveFirst {
				t.Fatalf("committed move and Resolve order = %t, %v", moveBeforeResolve, err)
			}
		})
	}
}

type concurrentMoveAttachmentPolicies struct {
	concurrentMovePolicies
	afterUploadLock func(context.Context, projects.Query) error
	sourceReads     int
}

func (p *concurrentMoveAttachmentPolicies) ReadAccess(ctx context.Context, tx projects.Query, actor, projectID string) ([]projects.IssueReadAccess, error) {
	access, err := p.Reader.ReadAccess(ctx, tx, actor, projectID)
	if err != nil || actor != "former-source" || p.afterUploadLock == nil {
		return access, err
	}
	p.sourceReads++
	if p.sourceReads == 2 {
		// Upload rechecks its source after taking the shared issue row lock.
		err = p.afterUploadLock(ctx, tx)
	}
	return access, err
}

func TestIssueMovePostgresSerializesAnAttachmentUpload(t *testing.T) {
	for _, tc := range []struct {
		name      string
		moveFirst bool
	}{{"upload first", false}, {"move first", true}} {
		t.Run(tc.name, func(t *testing.T) {
			operator, runtime, metadata := prepareIssueMoveFixture(t)
			role := pgx.Identifier{operator.Config().ConnConfig.RuntimeParams["search_path"] + "_writer"}.Sanitize()
			attachmentExec(t, operator, `GRANT SELECT ON issue_attachment_upload_policies,issue_attachment_upload_receipts TO `+role)
			attachmentExec(t, operator, `GRANT INSERT ON issue_attachments,issue_attachment_activity,issue_attachment_upload_receipts TO `+role)
			attachmentExec(t, operator, `GRANT USAGE ON SEQUENCE issue_attachment_activity_id_seq TO `+role)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reached := make(chan int32, 1)
			proceed := make(chan struct{})
			release := sync.OnceFunc(func() { close(proceed) })
			defer release()
			pauseUnderGuard := func(ctx context.Context, tx projects.Query) error {
				var backend int32
				if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&backend); err != nil {
					return err
				}
				reached <- backend
				select {
				case <-proceed:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			policy := &concurrentMoveAttachmentPolicies{concurrentMovePolicies: concurrentMovePolicies{issueMoveFixturePolicies: metadata}}
			if tc.moveFirst {
				policy.beforeMove = pauseUnderGuard
			} else {
				policy.afterUploadLock = pauseUnderGuard
			}
			reader := NewIssueReader(runtime, policy, nil)
			const payload = "Committed upload bytes"
			type uploadAnswer struct {
				result issues.AttachmentUploadResult
				err    error
			}
			moved, uploaded := make(chan error, 1), make(chan uploadAnswer, 1)
			move := func() {
				_, err := reader.MoveIssue(ctx, "maintainer", issues.IssueMoveDraft{
					IssueID: attachmentIssue, DestinationID: moveTargetProject, Revision: 1,
				})
				moved <- err
			}
			upload := func() {
				result, err := reader.UploadAttachments(ctx, "former-source", issues.AttachmentUploadDraft{
					IssueID: attachmentIssue, SubmissionKey: "issue-move-racing-upload",
					Files: []issues.IncomingAttachment{{Filename: "file.txt", Bytes: []byte(payload)}},
				})
				uploaded <- uploadAnswer{result, err}
			}
			if tc.moveFirst {
				go move()
			} else {
				go upload()
			}
			var blocker int32
			select {
			case blocker = <-reached:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if tc.moveFirst {
				go upload()
				waitForLifecycleBlock(t, ctx, operator, blocker, "WITH authorized_issues AS%")
			} else {
				go move()
				waitForLifecycleBlock(t, ctx, operator, blocker, "SELECT id::text FROM issues WHERE id=ANY%")
			}
			release()
			select {
			case err := <-moved:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var outcome uploadAnswer
			select {
			case outcome = <-uploaded:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			wantUpload := 0
			if tc.moveFirst {
				if len(outcome.result.Files) != 0 || !errors.Is(outcome.err, issues.ErrAttachmentUnavailable) {
					t.Fatalf("old-project upload = %+v, %v", outcome.result, outcome.err)
				}
			} else {
				if outcome.err != nil || len(outcome.result.Files) != 1 {
					t.Fatalf("winning upload = %+v, %v", outcome.result, outcome.err)
				}
				file, err := reader.ReadAttachment(ctx, "maintainer", attachmentIssue, outcome.result.Files[0].ID)
				if err != nil || string(file.Bytes) != payload || file.Filename != "file.txt" {
					t.Fatalf("destination did not retain the winning file: %+v, %v", file, err)
				}
				wantUpload = 1
			}
			var files, receipts, activity int
			err := operator.QueryRow(ctx, `SELECT
				(SELECT count(*) FROM issue_attachments WHERE issue_id=$1),
				(SELECT count(*) FROM issue_attachment_upload_receipts WHERE issue_id=$1),
				(SELECT count(*) FROM issue_attachment_activity WHERE issue_id=$1)`, attachmentIssue).Scan(&files, &receipts, &activity)
			if err != nil || files != wantUpload+1 || receipts != wantUpload || activity != wantUpload {
				t.Fatalf("upload file/receipt/activity = %d/%d/%d, %v", files, receipts, activity, err)
			}
		})
	}
}
