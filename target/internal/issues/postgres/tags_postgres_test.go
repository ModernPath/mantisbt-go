package postgres

import (
	"context"
	"errors"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

type tagTestProfiles map[string]string

func (p tagTestProfiles) Username(actor string) (string, bool) {
	u, ok := p[actor]
	return u, ok
}

func TestIssueTagsLifecycleAndDictionaryPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projPub  = "94800000-0000-4000-8000-000000000001"
		projPriv = "94800000-0000-4000-8000-000000000002"
		catPub   = "94800000-0000-4000-8000-000000000003"
		catPriv  = "94800000-0000-4000-8000-000000000004"
		issPub   = "94800000-0000-4000-8000-000000000005"
		issPriv  = "94800000-0000-4000-8000-000000000006"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projPub + `', 'Pub', true, true), ('` + projPriv + `', 'Priv', true, false)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catPub + `', '` + projPub + `', 'C1', true), ('` + catPriv + `', '` + projPriv + `', 'C2', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projPub + `', 'alice', 25), ('` + projPub + `', 'bob', 70), ('` + projPriv + `', 'bob', 70)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issPub + `', '` + projPub + `', '` + catPub + `', 'alice', 'PubIss', 'd', '', '', 'new', 'open', 'public'),
			('` + issPriv + `', '` + projPriv + `', '` + catPriv + `', 'bob', 'PrivIss', 'd', '', '', 'new', 'open', 'private')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed tags: %v", err)
		}
	}

	reader := NewIssueReader(pool, projectstore.New(pool), tagTestProfiles{"alice": "alice", "bob": "bob"})

	// 1. CreateTag + normalized duplicate check.
	tag, err := reader.CreateTag(ctx, "alice", "Security", "Security issues")
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	if _, err := reader.CreateTag(ctx, "bob", " security ", "dup"); !errors.Is(err, issues.ErrTagDuplicate) {
		t.Fatalf("expected ErrTagDuplicate, got %v", err)
	}

	// 2. Attach existing + newly created tags atomically.
	attached, err := reader.AttachIssueTags(ctx, "alice", issPub, []string{"Security", "Urgent"})
	if err != nil || len(attached) != 2 {
		t.Fatalf("AttachIssueTags: len=%d err=%v", len(attached), err)
	}
	if _, err := reader.AttachIssueTags(ctx, "bob", issPriv, []string{"Security"}); err != nil {
		t.Fatalf("AttachIssueTags priv: %v", err)
	}

	// 3. Permission-filtered dictionary usage count: alice sees 1 for Security, bob sees 2.
	aliceDict, err := reader.ListAuthorizedTags(ctx, "alice", "sec")
	if err != nil || len(aliceDict) != 1 || aliceDict[0].UsageCount != 1 {
		t.Fatalf("alice dict: %+v err=%v", aliceDict, err)
	}
	bobDict, err := reader.ListAuthorizedTags(ctx, "bob", "sec")
	if err != nil || len(bobDict) != 1 || bobDict[0].UsageCount != 2 {
		t.Fatalf("bob dict: %+v err=%v", bobDict, err)
	}

	// 4. Reconcile preserves unchanged association ID.
	var secAssocID string
	for _, a := range attached {
		if a.Name == "Security" {
			secAssocID = a.AssociationID
		}
	}
	reconciled, err := reader.ReconcileIssueTags(ctx, "bob", issPub, []string{"Security", "Triage"})
	if err != nil || len(reconciled) != 2 {
		t.Fatalf("ReconcileIssueTags: %+v err=%v", reconciled, err)
	}
	var keptID string
	for _, a := range reconciled {
		if a.Name == "Security" {
			keptID = a.AssociationID
		}
	}
	if keptID != secAssocID {
		t.Fatalf("reconcile did not preserve association ID: got %s, want %s", keptID, secAssocID)
	}

	// 5. UpdateTag preserves identity; RetireTag by alice is refused because issPriv is unreadable to alice.
	updated, err := reader.UpdateTag(ctx, "alice", tag.ID, "AppSec", "Updated")
	if err != nil || updated.ID != tag.ID || updated.Name != "AppSec" {
		t.Fatalf("UpdateTag: %+v err=%v", updated, err)
	}
	if err := reader.RetireTag(ctx, "alice", tag.ID); !errors.Is(err, issues.ErrTagForbidden) {
		t.Fatalf("expected RetireTag refusal for hidden linked issue, got %v", err)
	}
	if err := reader.RetireTag(ctx, "bob", tag.ID); err != nil {
		t.Fatalf("RetireTag by bob: %v", err)
	}
}
