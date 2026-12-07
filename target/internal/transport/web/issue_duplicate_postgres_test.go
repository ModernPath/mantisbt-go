package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
)

type duplicateFixtureFields struct{ *projectpostgres.Reader }

func (duplicateFixtureFields) CheckLifecycleFields(ctx context.Context, query projects.Query, _, _, issueID string,
	action projects.LifecycleFieldAction,
) (projects.LifecycleFieldDecision, error) {
	if action != projects.LifecycleFieldsResolve {
		return projects.LifecycleFieldsUnverified, nil
	}
	var value string
	err := query.QueryRow(ctx, `SELECT value FROM issue_custom_filter_values
		WHERE issue_id=$1::uuid AND legacy_field_id=505`, issueID).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return projects.LifecycleFieldsUnverified, nil
	}
	if err != nil {
		return projects.LifecycleFieldsUnverified, err
	}
	if value == "validated" {
		return projects.LifecycleFieldsAllowed, nil
	}
	return projects.LifecycleFieldsDenied, nil
}

type duplicateFixtureProfiles map[string]string

func (profiles duplicateFixtureProfiles) Username(actor string) (string, bool) {
	name, enabled := profiles[actor]
	return name, enabled
}

// TestCase c57cc202-caee-4d3f-a615-d2fe9ebc9650.
func TestDuplicateResolutionPostgresKeepsRequiredValuesAndFollowersAtomic(t *testing.T) {
	db, source := noteFixture(t)
	original, extra := workspaceFixtureID(802), workspaceFixtureID(803)
	const monitor, limited, disabled, existing = "source-monitor", "limited-source-monitor", "disabled-monitor", "existing-original-monitor"
	db.insert(t, 803, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level)
		VALUES ($1,$2,55),($1,$3,55),($1,$4,25),($1,$5,55),($1,$6,55)`,
		pilotProject, secondActor, monitor, limited, disabled, existing)
	db.exec(t, `INSERT INTO project_issue_read_policies(project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($1,10,25,40,'project')`, pilotProject)
	db.exec(t, "UPDATE issues SET assignee_id=$2,legacy_status=10,legacy_resolution=10 WHERE id=$1", source, secondActor)
	db.exec(t, "UPDATE issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20,visibility='private' WHERE id=$1", original)
	db.exec(t, `INSERT INTO issue_monitors(issue_id,actor_id)
		VALUES ($1,$3),($1,$4),($1,$5),($1,$6),($2,$4),($2,$7)`,
		source, original, firstActor, secondActor, monitor, limited, existing)
	db.exec(t, "INSERT INTO issue_monitors(issue_id,actor_id) VALUES ($1,$2)", source, disabled)
	db.exec(t, "INSERT INTO issue_custom_filter_values(issue_id,legacy_field_id,value) VALUES ($1,505,'validated')", source)
	db.exec(t, "GRANT UPDATE (status,legacy_status,resolution,legacy_resolution,write_revision) ON issues TO "+db.role)
	db.exec(t, "GRANT INSERT (source_issue_id,target_issue_id,relationship_type), UPDATE (relationship_type,version) ON issue_relationships TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_relationship_activity, issue_monitors TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION append_issue_duplicate_event(uuid,uuid,uuid,bigint) TO "+db.role)
	db.exec(t, "REVOKE ALL ON issue_duplicate_events FROM "+db.role)

	policies := projectpostgres.New(db.pool)
	profiles := duplicateFixtureProfiles{
		firstActor: firstActor, secondActor: secondActor, monitor: monitor, limited: limited, existing: existing,
	}
	reader := issuepostgres.NewIssueReader(db.pool, duplicateFixtureFields{policies}, profiles)
	attach := func(read *issuepostgres.IssueReader) {
		t.Helper()
		db.server.AttachQueue(reportingpostgres.NewQueue(db.pool, app.QueueAccess(policies, read), nil))
		if err := db.server.AttachIssueDuplicate(read); err != nil {
			t.Fatal(err)
		}
	}
	send := issueLifecycleHTTPS(t, db.server)
	inspectorPath := workspacePath + "?project=" + pilotProject + "&issue=" + source
	attach(issuepostgres.NewIssueReader(db.pool, policies, profiles))
	status, _, inspector := send(http.MethodGet, inspectorPath, db.session, "", http.Header{})
	if status != http.StatusOK || strings.Contains(inspector, `id="issue-duplicate-form"`) {
		t.Fatal("unverified Projects field support exposed the duplicate action")
	}
	attach(reader)
	for _, sibling := range []string{original, extra} {
		if err := reader.PutIssueRelationship(t.Context(), firstActor, source, sibling, issues.RelationshipRelated); err != nil {
			t.Fatal(err)
		}
	}
	var initialEdgeID string
	if err := db.admin.QueryRow(t.Context(), `SELECT id::text FROM issue_relationships
		WHERE source_issue_id=$1::uuid AND target_issue_id=$2::uuid`, source, original).Scan(&initialEdgeID); err != nil {
		t.Fatal(err)
	}
	snapshot := func(t *testing.T) string {
		t.Helper()
		var persisted string
		err := db.admin.QueryRow(t.Context(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM issue_relationships r),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_relationship_activity a),
			(SELECT jsonb_agg(to_jsonb(m) ORDER BY m.issue_id,m.actor_id) FROM issue_monitors m),
			(SELECT jsonb_agg(to_jsonb(v) ORDER BY v.issue_id,v.legacy_field_id) FROM issue_custom_filter_values v),
			(SELECT jsonb_agg(to_jsonb(c) ORDER BY c.id) FROM issue_changes c),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.change_id,f.field_key) FROM issue_change_fields f),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_duplicate_events e),
			(SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM issue_lifecycle_events e)
		)::text`).Scan(&persisted)
		if err != nil {
			t.Fatal(err)
		}
		return persisted
	}
	draft := issues.IssueDuplicateDraft{IssueID: source, OriginalID: original, Revision: 1}
	refuse := func(t *testing.T, candidate issues.IssueDuplicateDraft, want int, code string) {
		t.Helper()
		before := snapshot(t)
		proof := db.server.issueDuplicate.proof(firstActor, db.session, candidate.IssueID, candidate.Revision)
		payload := fmt.Sprintf(`{"revision":%d,"original_id":%q}`, candidate.Revision, candidate.OriginalID)
		status, _, body := send(http.MethodPost, issueDuplicatePath(candidate.IssueID), db.session, payload,
			http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}, issueDuplicateProofHeader: {proof}})
		if status != want || body != fmt.Sprintf("{\"error\":%q}\n", code) || snapshot(t) != before {
			t.Fatalf("refused duplicate = HTTP %d %q, want %d %q with no writes", status, body, want, code)
		}
	}
	attach(issuepostgres.NewIssueReader(db.pool, policies, profiles))
	refuse(t, draft, http.StatusUnprocessableEntity, "lifecycle_fields_unavailable")
	attach(reader)
	stale := draft
	stale.Revision = 2
	refuse(t, stale, http.StatusConflict, "issue_revision_stale")
	wrong := draft
	wrong.OriginalID = source
	refuse(t, wrong, http.StatusUnprocessableEntity, "invalid_lifecycle_action")
	wrong.OriginalID = workspaceFixtureID(899)
	refuse(t, wrong, http.StatusNotFound, "issue_unavailable")
	db.exec(t, "UPDATE issues SET project_id=$2 WHERE id=$1", original, otherPrivate)
	refuse(t, draft, http.StatusNotFound, "issue_unavailable")
	db.exec(t, "UPDATE issues SET project_id=$2 WHERE id=$1", original, pilotProject)

	db.exec(t, "DELETE FROM issue_custom_filter_values WHERE issue_id=$1 AND legacy_field_id=505", source)
	refuse(t, draft, http.StatusUnprocessableEntity, "lifecycle_fields_unavailable")
	db.exec(t, "INSERT INTO issue_custom_filter_values(issue_id,legacy_field_id,value) VALUES ($1,505,'invalid')", source)
	refuse(t, draft, http.StatusUnprocessableEntity, "lifecycle_fields_unavailable")
	db.exec(t, "UPDATE issue_custom_filter_values SET value='validated' WHERE issue_id=$1 AND legacy_field_id=505", source)
	db.exec(t, "INSERT INTO project_issue_write_policies(project_id,update_threshold) VALUES ($1,70)", pilotProject)
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	refuse(t, draft, http.StatusForbidden, "issue_lifecycle_forbidden")
	db.exec(t, `UPDATE project_issue_write_policies SET update_threshold=40,lifecycle='{"status_threshold":70}' WHERE project_id=$1`, pilotProject)
	refuse(t, draft, http.StatusForbidden, "issue_lifecycle_forbidden")
	db.exec(t, "UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	db.exec(t, `UPDATE project_issue_write_policies SET workflow='{"10":[]}' WHERE project_id=$1`, pilotProject)
	refuse(t, draft, http.StatusForbidden, "issue_lifecycle_forbidden")
	db.exec(t, `UPDATE project_issue_write_policies SET workflow='{}' WHERE project_id=$1`, pilotProject)
	if err := reader.PutIssueRelationship(t.Context(), firstActor, source, extra, issues.RelationshipParentOf); err != nil {
		t.Fatal(err)
	}
	refuse(t, draft, http.StatusUnprocessableEntity, "lifecycle_dependencies_blocked")
	if err := reader.PutIssueRelationship(t.Context(), firstActor, source, extra, issues.RelationshipRelated); err != nil {
		t.Fatal(err)
	}

	db.exec(t, `CREATE FUNCTION refuse_duplicate_fixture_write() RETURNS trigger LANGUAGE plpgsql
		AS $$ BEGIN RAISE EXCEPTION 'fixture refused duplicate %', TG_TABLE_NAME; END; $$`)
	for _, relation := range []string{"issue_monitors", "issue_change_fields", "issue_history", "issue_duplicate_events"} {
		t.Run(relation, func(t *testing.T) {
			db.exec(t, "CREATE TRIGGER refuse_duplicate_fixture_write BEFORE INSERT ON "+relation+
				" FOR EACH ROW EXECUTE FUNCTION refuse_duplicate_fixture_write()")
			t.Cleanup(func() { db.exec(t, "DROP TRIGGER refuse_duplicate_fixture_write ON "+relation) })
			before := snapshot(t)
			result, err := reader.ResolveDuplicate(t.Context(), firstActor, draft)
			var fault *pgconn.PgError
			if !errors.As(err, &fault) || fault.Message != "fixture refused duplicate "+relation ||
				result.Revision != 0 || snapshot(t) != before {
				t.Fatalf("duplicate fault on %s = %+v, %v or changed persistence", relation, result, err)
			}
		})
	}
	status, _, inspector = send(http.MethodGet, inspectorPath, db.session, "", http.Header{})
	proofField := regexp.MustCompile(`id="issue-duplicate-form"[^>]+data-proof="([A-Za-z0-9_-]+)"`)
	fields := proofField.FindStringSubmatch(inspector)
	if status != http.StatusOK || len(fields) != 2 {
		t.Fatal("Inspector did not offer the protected duplicate action")
	}
	request := fmt.Sprintf(`{"revision":1,"original_id":%q}`, original)
	before := snapshot(t)
	status, _, _ = send(http.MethodPost, issueDuplicatePath(source), db.session, request,
		http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}, issueDuplicateProofHeader: {"forged"}})
	if status != http.StatusForbidden || snapshot(t) != before {
		t.Fatal("duplicate request with a forged proof reached persistence")
	}
	status, _, payload := send(http.MethodPost, issueDuplicatePath(source), db.session, request,
		http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}, issueDuplicateProofHeader: {fields[1]}})
	var saved struct{ Revision, Status, Resolution int }
	if status != http.StatusOK || json.Unmarshal([]byte(payload), &saved) != nil ||
		saved.Revision != 2 || saved.Status != 80 || saved.Resolution != 60 || strings.Contains(payload, original) {
		t.Fatalf("protected duplicate returned HTTP %d %q", status, payload)
	}
	status, _, inspector = send(http.MethodGet, inspectorPath, db.session, "", http.Header{})
	if status != http.StatusOK || proofField.MatchString(inspector) ||
		!strings.Contains(inspector, `data-issue-resolution="duplicate"`) ||
		!strings.Contains(inspector, `data-history-type="issue_duplicate_resolved"`) {
		t.Fatal("Inspector did not show committed resolution and attribution")
	}
	var sourceResolution, originalResolution, retained, edgeID string
	var sourceStatus, sourceResolutionCode, originalStatus, originalResolutionCode, originalRevision int
	var edgeKind, edgeVersion, attributed, privateFacts, lifecycleFacts int
	var typed bool
	err := db.admin.QueryRow(t.Context(), `SELECT source.legacy_status,source.resolution,source.legacy_resolution,
		original.legacy_status,original.resolution,original.legacy_resolution,original.write_revision,
		value.value,edge.id::text,edge.relationship_type,edge.version,
		(SELECT count(*) FROM issue_relationship_activity WHERE event_type='relationship_changed' AND actor_id=$3
		  AND ((issue_id=source.id AND sibling_id=original.id) OR (issue_id=original.id AND sibling_id=source.id))),
		(SELECT count(*) FROM issue_duplicate_events event JOIN issue_changes change ON change.id=event.change_id
		 WHERE event.issue_id=source.id AND event.original_issue_id=original.id AND event.relationship_id=edge.id
		   AND event.actor_id=$3 AND event.occurred_at=source.updated_at AND change.revision=source.write_revision),
		(SELECT count(*) FROM issue_lifecycle_events),
		(SELECT jsonb_object_agg(f.field_key,jsonb_build_array(f.previous_value,f.edited_value)) =
			'{"status":["new","resolved"],"resolution":["open","duplicate"]}'::jsonb
		 FROM issue_changes c JOIN issue_change_fields f ON f.change_id=c.id
		 WHERE c.issue_id=source.id AND c.revision=source.write_revision)
		FROM issues source JOIN issues original ON original.id=$2::uuid
		JOIN issue_relationships edge ON edge.source_issue_id=source.id AND edge.target_issue_id=original.id
		JOIN issue_custom_filter_values value ON value.issue_id=source.id AND value.legacy_field_id=505
		WHERE source.id=$1::uuid`, source, original, firstActor).Scan(&sourceStatus, &sourceResolution, &sourceResolutionCode,
		&originalStatus, &originalResolution, &originalResolutionCode, &originalRevision,
		&retained, &edgeID, &edgeKind, &edgeVersion, &attributed, &privateFacts, &lifecycleFacts, &typed)
	if err != nil || sourceStatus != 80 || sourceResolution != "duplicate" || sourceResolutionCode != 60 ||
		originalStatus != 80 || originalResolution != "fixed" || originalResolutionCode != 20 ||
		originalRevision != 1 || retained != "validated" || edgeID != initialEdgeID || edgeKind != 0 ||
		edgeVersion != 2 || attributed != 2 || privateFacts != 1 || lifecycleFacts != 0 || !typed {
		t.Fatalf("duplicate source = %d %q %d, original = %d %q %d revision %d, field=%q, edge=%q kind=%d version=%d, relationship audit=%d duplicate facts=%d lifecycle facts=%d typed=%t, %v",
			sourceStatus, sourceResolution, sourceResolutionCode, originalStatus, originalResolution, originalResolutionCode,
			originalRevision, retained, edgeID, edgeKind, edgeVersion, attributed, privateFacts, lifecycleFacts, typed, err)
	}
	for _, item := range []struct {
		id   string
		want []string
	}{
		{source, []string{firstActor, secondActor, monitor, limited, disabled}},
		{original, []string{firstActor, secondActor, monitor, existing}},
	} {
		var followers []string
		err := db.admin.QueryRow(t.Context(), `SELECT array_agg(actor_id ORDER BY actor_id)
			FROM issue_monitors WHERE issue_id=$1`, item.id).Scan(&followers)
		slices.Sort(item.want)
		if err != nil || !slices.Equal(followers, item.want) {
			t.Fatalf("issue followers = %v, want %v, error %v", followers, item.want, err)
		}
	}
	_, err = db.pool.Exec(t.Context(), "SELECT id FROM issue_duplicate_events")
	var denied *pgconn.PgError
	if !errors.As(err, &denied) || denied.Code != "42501" {
		t.Fatalf("runtime role could inspect private duplicate facts: %v", err)
	}
}
