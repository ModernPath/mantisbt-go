package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueMonitorsAndMentionsPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projPub  = "94900000-0000-4000-8000-000000000001"
		projPriv = "94900000-0000-4000-8000-000000000002"
		catPub   = "94900000-0000-4000-8000-000000000003"
		catPriv  = "94900000-0000-4000-8000-000000000004"
		issPub   = "94900000-0000-4000-8000-000000000005"
		issPriv  = "94900000-0000-4000-8000-000000000006"
		noteID   = "94900000-0000-4000-8000-000000000007"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projPub + `', 'Pub949', true, true), ('` + projPriv + `', 'Priv949', true, false)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catPub + `', '` + projPub + `', 'C1', true), ('` + catPriv + `', '` + projPriv + `', 'C2', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projPub + `', 'alice', 25), ('` + projPub + `', 'bob', 55), ('` + projPub + `', 'carol', 25), ('` + projPriv + `', 'bob', 70)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issPub + `', '` + projPub + `', '` + catPub + `', 'alice', 'Pub949', 'd', '', '', 'new', 'open', 'public'),
			('` + issPriv + `', '` + projPriv + `', '` + catPriv + `', 'bob', 'Priv949', 'd', '', '', 'new', 'open', 'private')`,
		`INSERT INTO issue_notes (id, issue_id, author_id, note, visibility) VALUES ('` + noteID + `', '` + issPriv + `', 'bob', 'note body', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed monitors/mentions: %v", err)
		}
	}

	profiles := tagTestProfiles{"alice": "alice", "bob": "bob", "carol": "carol"}
	reader := NewIssueReader(pool, projectstore.New(pool), profiles)

	// 1. Self monitoring + idempotency + scoped visibility.
	if err := reader.StartMonitoring(ctx, "alice", "alice", issPub); err != nil {
		t.Fatalf("alice StartMonitoring self: %v", err)
	}
	if err := reader.StartMonitoring(ctx, "alice", "alice", issPub); err != nil {
		t.Fatalf("alice StartMonitoring idempotent: %v", err)
	}
	// Reporter cannot add another actor.
	if err := reader.StartMonitoring(ctx, "alice", "carol", issPub); !errors.Is(err, issues.ErrMonitorForbidden) {
		t.Fatalf("expected ErrMonitorForbidden for reporter managing other, got %v", err)
	}
	// Developer (bob) can add carol.
	if err := reader.StartMonitoring(ctx, "bob", "carol", issPub); err != nil {
		t.Fatalf("bob StartMonitoring carol: %v", err)
	}
	// Target without read access cannot be added to private issue.
	if err := reader.StartMonitoring(ctx, "bob", "alice", issPriv); !errors.Is(err, issues.ErrMonitorForbidden) {
		t.Fatalf("expected ErrMonitorForbidden for unreadable target, got %v", err)
	}

	// ListMonitors: alice (reporter < list_monitors_threshold=55) sees only self.
	aliceList, err := reader.ListMonitors(ctx, "alice", issPub)
	if err != nil || len(aliceList) != 1 || aliceList[0].ActorID != "alice" {
		t.Fatalf("alice ListMonitors = %+v, err=%v", aliceList, err)
	}
	// bob (developer >= 55) sees both alice and carol.
	bobList, err := reader.ListMonitors(ctx, "bob", issPub)
	if err != nil || len(bobList) != 2 {
		t.Fatalf("bob ListMonitors = %+v, err=%v", bobList, err)
	}

	// StopMonitoring.
	if err := reader.StopMonitoring(ctx, "bob", "carol", issPub); err != nil {
		t.Fatalf("bob StopMonitoring carol: %v", err)
	}
	bobList, err = reader.ListMonitors(ctx, "bob", issPub)
	if err != nil || len(bobList) != 1 || bobList[0].ActorID != "alice" {
		t.Fatalf("after stop ListMonitors = %+v, err=%v", bobList, err)
	}

	// Verify history entries: 2 monitor_added (alice, carol) + 1 monitor_removed (carol).
	var addedCnt, removedCnt int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE event_type='monitor_added'), count(*) FILTER (WHERE event_type='monitor_removed') FROM issue_history WHERE issue_id=$1::uuid`, issPub).Scan(&addedCnt, &removedCnt); err != nil {
		t.Fatalf("query history: %v", err)
	}
	if addedCnt != 2 || removedCnt != 1 {
		t.Fatalf("history counts added=%d removed=%d, want 2/1", addedCnt, removedCnt)
	}

	// 2. Rollback monitor insert if issue_history insert fails.
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION fail_monitor_history() RETURNS trigger AS $$ BEGIN IF NEW.event_type = 'monitor_added' THEN RAISE EXCEPTION 'history failure'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql;
		CREATE TRIGGER trg_fail_monitor_history BEFORE INSERT ON issue_history FOR EACH ROW EXECUTE FUNCTION fail_monitor_history();`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := reader.StartMonitoring(ctx, "bob", "carol", issPub); err == nil {
		t.Fatalf("expected error from history trigger")
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER trg_fail_monitor_history ON issue_history; DROP FUNCTION fail_monitor_history();`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	bobAfterFail, err := reader.ListMonitors(ctx, "bob", issPub)
	if err != nil || len(bobAfterFail) != 1 {
		t.Fatalf("monitor insert should have rolled back, got %+v, err=%v", bobAfterFail, err)
	}

	// 3. ExtractMentions token rules.
	got := issues.ExtractMentions("Hi @alice, \\@escaped ` @ignored ` mail@example.com and @bob! Also @alice again.", '@')
	want := []string{"alice", "bob"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractMentions = %v, want %v", got, want)
	}

	// 4. RecordIssueMentions: deduplication, self-exclusion, unreadable target exclusion.
	resolve := func(u string) (string, bool) {
		if _, ok := profiles[u]; ok {
			return u, true
		}
		return "", false
	}
	if err := reader.RecordIssueMentions(ctx, "bob", issPub, nil, []string{"bob", "alice", "alice", "carol", "unknown"}, resolve); err != nil {
		t.Fatalf("RecordIssueMentions pub: %v", err)
	}
	var pubMentions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_mentions WHERE issue_id=$1::uuid`, issPub).Scan(&pubMentions); err != nil {
		t.Fatalf("count pub mentions: %v", err)
	}
	if pubMentions != 2 { // alice and carol (bob self-mention excluded, alice deduplicated)
		t.Fatalf("pubMentions = %d, want 2", pubMentions)
	}

	// Private issue note mention: alice cannot read issPriv so alice is excluded.
	nid := noteID
	if err := reader.RecordIssueMentions(ctx, "bob", issPriv, &nid, []string{"alice", "bob"}, resolve); err != nil {
		t.Fatalf("RecordIssueMentions priv: %v", err)
	}
	var privMentions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_mentions WHERE issue_id=$1::uuid`, issPriv).Scan(&privMentions); err != nil {
		t.Fatalf("count priv mentions: %v", err)
	}
	if privMentions != 0 {
		t.Fatalf("privMentions = %d, want 0", privMentions)
	}
}
