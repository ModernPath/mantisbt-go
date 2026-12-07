package web

import (
	"context"
	"errors"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueRelationshipPostgresDirectionalWrite(t *testing.T) {
	db, from := noteFixture(t)
	to := workspaceFixtureID(802)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	writer, ok := any(reader).(interface {
		PutIssueRelationship(context.Context, string, string, string, int) error
	})
	if !ok {
		t.Fatal("ordinary issue relationship command is unavailable")
	}
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON issue_relationships TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_relationship_activity TO "+db.role)
	if err := writer.PutIssueRelationship(context.Background(), firstActor, to, from, 2); err != nil {
		t.Fatalf("relationship write: %v", err)
	}
	ctx := context.Background()
	var id string
	var kind int
	var version int64
	if err := db.admin.QueryRow(ctx, `SELECT id::text, relationship_type, version FROM issue_relationships
		WHERE source_issue_id=$1 AND target_issue_id=$2`, from, to).Scan(&id, &kind, &version); err != nil || kind != 3 || version != 1 {
		t.Fatalf("normalized relationship = type %d version %d (%v)", kind, version, err)
	}
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipChildOf); err != nil {
		t.Fatal(err)
	}
	assertActivity := func(want int) {
		t.Helper()
		var events int
		if err := db.admin.QueryRow(ctx, `SELECT count(*) FROM issue_relationship_activity WHERE issue_id IN ($1,$2)`, from, to).Scan(&events); err != nil || events != want {
			t.Fatalf("relationship attribution count = %d (%v), want %d", events, err, want)
		}
	}
	assertActivity(2)
	preview, err := reader.ReadIssueRelationshipRemoval(ctx, firstActor, from, id)
	if err != nil || preview.Version != 1 || preview.Kind != issues.RelationshipChildOf || preview.SiblingID != to {
		t.Fatalf("complementary removal state = %+v (%v)", preview, err)
	}
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipRelated); err != nil {
		t.Fatal(err)
	}
	if err := reader.RemoveIssueRelationship(ctx, firstActor, from, id, preview.Version); !errors.Is(err, issues.ErrRelationshipStale) {
		t.Fatalf("stale removal = %v", err)
	}
	assertActivity(4)
	db.exec(t, `CREATE FUNCTION refuse_second_relationship_event() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.issue_id > NEW.sibling_id THEN RAISE EXCEPTION 'fixture second relationship event fault'; END IF;
		RETURN NEW; END; $$;
		CREATE TRIGGER refuse_second_relationship_event BEFORE INSERT ON issue_relationship_activity
		FOR EACH ROW EXECUTE FUNCTION refuse_second_relationship_event()`)
	if err := reader.RemoveIssueRelationship(ctx, firstActor, from, id, 2); err == nil {
		t.Fatal("late relationship audit fault did not roll back removal")
	}
	assertActivity(4)
	if stillPresent, err := reader.ReadIssueRelationshipRemoval(ctx, firstActor, from, id); err != nil || stillPresent.Version != 2 || stillPresent.Kind != issues.RelationshipRelated {
		t.Fatalf("fault changed relationship = %+v (%v)", stillPresent, err)
	}
	db.exec(t, `DROP TRIGGER refuse_second_relationship_event ON issue_relationship_activity`)
	if err := reader.RemoveIssueRelationship(ctx, firstActor, from, id, 2); err != nil {
		t.Fatal(err)
	}
	assertActivity(6)
	if _, err := reader.ReadIssueRelationshipRemoval(ctx, firstActor, from, id); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("removed relationship confirmation = %v", err)
	}

	db.exec(t, `UPDATE issues SET project_id=$2 WHERE id=$1`, to, otherPrivate)
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipRelated); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("hidden sibling write = %v", err)
	}
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,10)`, otherPrivate, firstActor)
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipRelated); err != nil {
		t.Fatalf("visible sibling with no update permission = %v", err)
	}
	if err := writer.PutIssueRelationship(ctx, firstActor, to, from, issues.RelationshipParentOf); !errors.Is(err, issues.ErrRelationshipForbidden) {
		t.Fatalf("source without update permission = %v", err)
	}
	if err := db.admin.QueryRow(ctx, `SELECT id::text FROM issue_relationships WHERE source_issue_id=$1 AND target_issue_id=$2`, from, to).Scan(&id); err != nil {
		t.Fatal(err)
	}
	assertActivity(8)
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, otherPrivate, firstActor)
	if err := reader.RemoveIssueRelationship(ctx, firstActor, from, id, 1); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("remove after sibling visibility withdrawal = %v", err)
	}
	assertActivity(8)

	for _, refused := range []struct {
		sibling string
		kind    int
		want    error
	}{
		{from, issues.RelationshipRelated, issues.ErrInvalidRelationship},
		{"malformed", issues.RelationshipRelated, issues.ErrInvalidRelationship},
		{to, issues.RelationshipDuplicateOf, issues.ErrInvalidRelationship},
		{workspaceFixtureID(803), issues.RelationshipRelated, issues.ErrIssueUnavailable},
	} {
		if err := writer.PutIssueRelationship(ctx, firstActor, from, refused.sibling, refused.kind); !errors.Is(err, refused.want) {
			t.Fatalf("refused link to %q kind %d = %v, want %v", refused.sibling, refused.kind, err, refused.want)
		}
	}
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,10)`, otherPrivate, firstActor)
	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1`, from)
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipParentOf); !errors.Is(err, issues.ErrRelationshipForbidden) {
		t.Fatalf("reported relationship from read-only source = %v", err)
	}
	db.exec(t, `UPDATE issues SET status='new',legacy_status=10 WHERE id=$1`, from)
	db.exec(t, `UPDATE issue_relationships SET relationship_type=0,version=2 WHERE id=$1`, id)
	if err := writer.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipRelated); !errors.Is(err, issues.ErrRelationshipForbidden) {
		t.Fatalf("ordinary change replaced a duplicate marker: %v", err)
	}
	var remainingKind int
	var remainingVersion int64
	if err := db.admin.QueryRow(ctx, `SELECT relationship_type,version FROM issue_relationships WHERE id=$1`, id).Scan(&remainingKind, &remainingVersion); err != nil || remainingKind != 0 || remainingVersion != 2 {
		t.Fatalf("refusals changed the only remaining edge = %d %d (%v)", remainingKind, remainingVersion, err)
	}
	assertActivity(8)
}
