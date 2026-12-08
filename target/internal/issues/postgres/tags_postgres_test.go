package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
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

func TestIssueTagsDetachUpdateRetireAndCapPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projID     = "94820000-0000-4000-8000-000000000001"
		catID      = "94820000-0000-4000-8000-000000000002"
		issOpen    = "94820000-0000-4000-8000-000000000003"
		issClosed  = "94820000-0000-4000-8000-000000000004"
		unlinkedID = "94820000-0000-4000-8000-000000000099"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'TagRules', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES
			('` + projID + `', 'viewer', 10),
			('` + projID + `', 'alice', 25),
			('` + projID + `', 'bob', 70)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issOpen + `', '` + projID + `', '` + catID + `', 'alice', 'OpenIss', 'd', '', '', 'new', 'open', 'public'),
			('` + issClosed + `', '` + projID + `', '` + catID + `', 'alice', 'ClosedIss', 'd', '', '', 'closed', 'fixed', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed tag rules: %v", err)
		}
	}

	reader := NewIssueReader(pool, projectstore.New(pool), tagTestProfiles{
		"viewer": "viewer",
		"alice":  "alice",
		"bob":    "bob",
	})

	// 1. Tag creator CanDetach parity + DetachIssueTag idempotent absent link vs unauthorized.
	creatorTag, err := reader.CreateTag(ctx, "alice", "CreatorOwned", "init")
	if err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	if _, err := reader.AttachIssueTags(ctx, "bob", issOpen, []string{creatorTag.Name}); err != nil {
		t.Fatalf("AttachIssueTags by bob: %v", err)
	}
	listForAlice, err := reader.ListIssueTags(ctx, "alice", issOpen)
	if err != nil || len(listForAlice) != 1 || !listForAlice[0].CanDetach {
		t.Fatalf("expected CanDetach=true for tag creator alice: %+v err=%v", listForAlice, err)
	}
	if err := reader.DetachIssueTag(ctx, "alice", issOpen, creatorTag.ID); err != nil {
		t.Fatalf("DetachIssueTag by tag creator alice: %v", err)
	}
	// Absent link is an idempotent no-op for authorized actor, but ErrTagForbidden for viewer.
	if err := reader.DetachIssueTag(ctx, "alice", issOpen, unlinkedID); err != nil {
		t.Fatalf("expected idempotent no-op for absent link, got %v", err)
	}
	if err := reader.DetachIssueTag(ctx, "viewer", issOpen, unlinkedID); !errors.Is(err, issues.ErrTagForbidden) {
		t.Fatalf("expected ErrTagForbidden for viewer on absent link, got %v", err)
	}

	// 2. ReconcileIssueTags accepts UUID of an active tag_definitions row.
	if _, err := reader.ReconcileIssueTags(ctx, "bob", issOpen, []string{creatorTag.ID}); err != nil {
		t.Fatalf("ReconcileIssueTags by UUID: %v", err)
	}

	// 3. UpdateTag: description-only emits no history; semantic rename emits tag_renamed.
	if _, err := reader.UpdateTag(ctx, "alice", creatorTag.ID, "CreatorOwned", "updated desc"); err != nil {
		t.Fatalf("UpdateTag description-only: %v", err)
	}
	var renameCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='tag_renamed'`, issOpen).Scan(&renameCount); err != nil {
		t.Fatalf("query tag_renamed count: %v", err)
	}
	if renameCount != 0 {
		t.Fatalf("expected 0 tag_renamed events for description-only update, got %d", renameCount)
	}
	if _, err := reader.UpdateTag(ctx, "alice", creatorTag.ID, "RenamedTag", "updated desc"); err != nil {
		t.Fatalf("UpdateTag semantic rename: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='tag_renamed'`, issOpen).Scan(&renameCount); err != nil {
		t.Fatalf("query tag_renamed count after rename: %v", err)
	}
	if renameCount != 1 {
		t.Fatalf("expected 1 tag_renamed event after semantic rename, got %d", renameCount)
	}
	var evActor, evType, evPrev, evNew string
	if err := pool.QueryRow(ctx, `SELECT actor_id, event_type, previous_name, new_name FROM issue_tag_events WHERE issue_id=$1::uuid AND tag_id=$2::uuid`, issOpen, creatorTag.ID).Scan(&evActor, &evType, &evPrev, &evNew); err != nil {
		t.Fatalf("query issue_tag_events: %v", err)
	}
	if evActor != "alice" || evType != "tag_renamed" || evPrev != "CreatorOwned" || evNew != "RenamedTag" {
		t.Fatalf("unexpected issue_tag_events row: actor=%q type=%q prev=%q new=%q", evActor, evType, evPrev, evNew)
	}

	// 4. RetireTag bumps write_revision and emits tag_detached.
	var revBefore int
	if err := pool.QueryRow(ctx, `SELECT write_revision FROM issues WHERE id=$1::uuid`, issOpen).Scan(&revBefore); err != nil {
		t.Fatalf("read write_revision before retire: %v", err)
	}
	if err := reader.RetireTag(ctx, "bob", creatorTag.ID); err != nil {
		t.Fatalf("RetireTag: %v", err)
	}
	var revAfter, detachCount int
	if err := pool.QueryRow(ctx, `SELECT write_revision FROM issues WHERE id=$1::uuid`, issOpen).Scan(&revAfter); err != nil {
		t.Fatalf("read write_revision after retire: %v", err)
	}
	if revAfter != revBefore+1 {
		t.Fatalf("expected write_revision %d after RetireTag, got %d", revBefore+1, revAfter)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='tag_detached' AND actor_id='bob'`, issOpen).Scan(&detachCount); err != nil {
		t.Fatalf("query tag_detached count: %v", err)
	}
	if detachCount != 1 {
		t.Fatalf("expected 1 tag_detached event after RetireTag, got %d", detachCount)
	}

	// 5. RetireTag blocked on closed issue.
	closedTag, err := reader.CreateTag(ctx, "bob", "ClosedTag", "")
	if err != nil {
		t.Fatalf("CreateTag closedTag: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO issue_tag_associations (issue_id, tag_id, attached_by) VALUES ($1::uuid, $2::uuid, 'bob')`, issClosed, closedTag.ID); err != nil {
		t.Fatalf("seed closed issue tag association: %v", err)
	}
	if err := reader.RetireTag(ctx, "bob", closedTag.ID); !errors.Is(err, issues.ErrTagForbidden) {
		t.Fatalf("expected ErrTagForbidden when retiring tag on closed issue, got %v", err)
	}

	// 6. 256-tag cap enforced on AttachIssueTags and ReconcileIssueTags.
	tooMany := make([]string, 257)
	for i := range tooMany {
		tooMany[i] = "cap-tag"
	}
	if _, err := reader.AttachIssueTags(ctx, "bob", issOpen, tooMany); !errors.Is(err, issues.ErrInvalidTagName) {
		t.Fatalf("expected ErrInvalidTagName for >256 tags in AttachIssueTags, got %v", err)
	}
	if _, err := reader.ReconcileIssueTags(ctx, "bob", issOpen, tooMany); !errors.Is(err, issues.ErrInvalidTagName) {
		t.Fatalf("expected ErrInvalidTagName for >256 tags in ReconcileIssueTags, got %v", err)
	}
}

func TestIssueTagsAttachByUUIDAndWildcardPrefixPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projID    = "94830000-0000-4000-8000-000000000001"
		catID     = "94830000-0000-4000-8000-000000000002"
		issID     = "94830000-0000-4000-8000-000000000003"
		missingID = "94830000-0000-4000-8000-000000000099"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'TagUUIDWild', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projID + `', 'bob', 70)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + projID + `', '` + catID + `', 'bob', 'Iss', 'd', '', '', 'new', 'open', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed uuid/wildcard test: %v", err)
		}
	}

	reader := NewIssueReader(pool, projectstore.New(pool), tagTestProfiles{"bob": "bob"})

	activeTag, err := reader.CreateTag(ctx, "bob", "AlphaTag", "")
	if err != nil {
		t.Fatalf("CreateTag active: %v", err)
	}
	retiredTag, err := reader.CreateTag(ctx, "bob", "RetiredTag", "")
	if err != nil {
		t.Fatalf("CreateTag retired: %v", err)
	}
	if err := reader.RetireTag(ctx, "bob", retiredTag.ID); err != nil {
		t.Fatalf("RetireTag: %v", err)
	}

	// AttachIssueTags by canonical UUID succeeds for active tag.
	attached, err := reader.AttachIssueTags(ctx, "bob", issID, []string{" " + activeTag.ID + " "})
	if err != nil || len(attached) != 1 || attached[0].TagID != activeTag.ID {
		t.Fatalf("AttachIssueTags by UUID: %+v err=%v", attached, err)
	}
	// Missing UUID -> ErrTagNotFound; retired UUID -> ErrTagRetired.
	if _, err := reader.AttachIssueTags(ctx, "bob", issID, []string{missingID}); !errors.Is(err, issues.ErrTagNotFound) {
		t.Fatalf("expected ErrTagNotFound for missing UUID, got %v", err)
	}
	if _, err := reader.AttachIssueTags(ctx, "bob", issID, []string{retiredTag.ID}); !errors.Is(err, issues.ErrTagRetired) {
		t.Fatalf("expected ErrTagRetired for retired UUID, got %v", err)
	}

	// Wildcard-safe prefix search: '%', '_', '\' do not match unrelated tags.
	for _, q := range []string{"%", "_", `\`} {
		got, err := reader.ListAuthorizedTags(ctx, "bob", q)
		if err != nil {
			t.Fatalf("ListAuthorizedTags(%q): %v", q, err)
		}
		if len(got) != 0 {
			t.Fatalf("expected 0 matches for wildcard query %q, got %+v", q, got)
		}
	}
}

func TestIssueTagsReconcileEmptyFilteredAndConcurrentRacePostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projID = "94840000-0000-4000-8000-000000000001"
		catID  = "94840000-0000-4000-8000-000000000002"
		issID  = "94840000-0000-4000-8000-000000000003"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'TagGaps', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projID + `', 'bob', 70)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + projID + `', '` + catID + `', 'bob', 'GapIss', 'd', '', '', 'new', 'open', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed tag gaps test: %v", err)
		}
	}

	reader := NewIssueReader(pool, projectstore.New(pool), tagTestProfiles{"bob": "bob"})

	// 1. Empty-set ReconcileIssueTags clears all attached tags.
	if _, err := reader.AttachIssueTags(ctx, "bob", issID, []string{"ClearA", "ClearB"}); err != nil {
		t.Fatalf("AttachIssueTags before empty reconcile: %v", err)
	}
	cleared, err := reader.ReconcileIssueTags(ctx, "bob", issID, []string{})
	if err != nil || len(cleared) != 0 {
		t.Fatalf("ReconcileIssueTags empty: len=%d err=%v", len(cleared), err)
	}
	remaining, err := reader.ListIssueTags(ctx, "bob", issID)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("ListIssueTags after empty reconcile: len=%d err=%v", len(remaining), err)
	}

	// 2. ListAuthorizedTagsFiltered: unusedOnly=true and page=2 pagination.
	for i := 1; i <= 25; i++ {
		if _, err := reader.CreateTag(ctx, "bob", fmt.Sprintf("pgtag-%02d", i), ""); err != nil {
			t.Fatalf("CreateTag pgtag-%02d: %v", i, err)
		}
	}
	if _, err := reader.AttachIssueTags(ctx, "bob", issID, []string{"pgtag-01"}); err != nil {
		t.Fatalf("AttachIssueTags pgtag-01: %v", err)
	}
	unusedPage1, err := reader.ListAuthorizedTagsFiltered(ctx, "bob", "pgtag-", true, 1)
	if err != nil || len(unusedPage1) != 20 {
		t.Fatalf("ListAuthorizedTagsFiltered unused page 1: len=%d err=%v", len(unusedPage1), err)
	}
	for _, tg := range unusedPage1 {
		if tg.Name == "pgtag-01" || tg.UsageCount != 0 {
			t.Fatalf("unexpected used tag in unusedOnly=true page 1: %+v", tg)
		}
	}
	unusedPage2, err := reader.ListAuthorizedTagsFiltered(ctx, "bob", "pgtag-", true, 2)
	if err != nil || len(unusedPage2) != 4 {
		t.Fatalf("ListAuthorizedTagsFiltered unused page 2: len=%d err=%v", len(unusedPage2), err)
	}

	// 3. Concurrent AttachIssueTags race safety.
	if _, err := reader.ReconcileIssueTags(ctx, "bob", issID, []string{}); err != nil {
		t.Fatalf("clear before race test: %v", err)
	}
	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := reader.AttachIssueTags(ctx, "bob", issID, []string{"RaceTagA", "RaceTagB"})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent AttachIssueTags failed: %v", err)
		}
	}
	finalTags, err := reader.ListIssueTags(ctx, "bob", issID)
	if err != nil || len(finalTags) != 2 {
		t.Fatalf("expected 2 tags after concurrent attach, got len=%d err=%v", len(finalTags), err)
	}
}
