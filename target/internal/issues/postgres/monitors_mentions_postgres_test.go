package postgres

import (
	"context"
	"errors"
	"slices"
	"sync"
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

	// Verify typed actor/target attribution in issue_monitor_events.
	type monEvent struct {
		actor, target, action string
	}
	rows, err := pool.Query(ctx, `SELECT actor_id, target_actor_id, action FROM issue_monitor_events WHERE issue_id=$1::uuid ORDER BY id`, issPub)
	if err != nil {
		t.Fatalf("query issue_monitor_events: %v", err)
	}
	var events []monEvent
	for rows.Next() {
		var ev monEvent
		if err := rows.Scan(&ev.actor, &ev.target, &ev.action); err != nil {
			rows.Close()
			t.Fatalf("scan issue_monitor_events: %v", err)
		}
		events = append(events, ev)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("rows issue_monitor_events: %v", err)
	}
	wantEvents := []monEvent{
		{actor: "alice", target: "alice", action: "added"},
		{actor: "bob", target: "carol", action: "added"},
		{actor: "bob", target: "carol", action: "removed"},
	}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("issue_monitor_events = %+v, want %+v", events, wantEvents)
	}

	// Custom add_monitors_threshold (25) and remove_monitors_threshold (70) override manage_monitors_threshold (55).
	if _, err := pool.Exec(ctx, `INSERT INTO issue_monitor_policies (project_id, monitor_threshold, manage_monitors_threshold, add_monitors_threshold, remove_monitors_threshold, list_monitors_threshold)
		VALUES ($1::uuid, 25, 55, 25, 70, 55)`, projPub); err != nil {
		t.Fatalf("insert custom monitor policy: %v", err)
	}
	if err := reader.StartMonitoring(ctx, "alice", "carol", issPub); err != nil {
		t.Fatalf("alice StartMonitoring carol with add_monitors_threshold=25: %v", err)
	}
	if err := reader.StopMonitoring(ctx, "bob", "carol", issPub); !errors.Is(err, issues.ErrMonitorForbidden) {
		t.Fatalf("expected ErrMonitorForbidden for bob StopMonitoring carol with remove_monitors_threshold=70, got %v", err)
	}
	// Restore policy or clean up carol via self-stop so subsequent count assertion remains 1.
	if err := reader.StopMonitoring(ctx, "carol", "carol", issPub); err != nil {
		t.Fatalf("carol self StopMonitoring: %v", err)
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

func TestMentionConfigAndSpans(t *testing.T) {
	// LoadMentionConfig defaults and overrides.
	cfg, err := issues.LoadMentionConfig(func(string) string { return "" })
	if err != nil || !cfg.Enabled || cfg.Marker != '@' {
		t.Fatalf("default LoadMentionConfig = %+v, err=%v", cfg, err)
	}
	cfg, err = issues.LoadMentionConfig(func(k string) string {
		switch k {
		case "MANTIS_PILOT_MENTIONS_ENABLED":
			return "false"
		case "MANTIS_PILOT_MENTION_MARKER":
			return "!"
		default:
			return ""
		}
	})
	if err != nil || cfg.Enabled || cfg.Marker != '!' {
		t.Fatalf("override LoadMentionConfig = %+v, err=%v", cfg, err)
	}
	if _, err := issues.LoadMentionConfig(func(k string) string {
		if k == "MANTIS_PILOT_MENTIONS_ENABLED" {
			return "maybe"
		}
		return ""
	}); err == nil {
		t.Fatalf("expected error for invalid MANTIS_PILOT_MENTIONS_ENABLED")
	}
	if _, err := issues.LoadMentionConfig(func(k string) string {
		if k == "MANTIS_PILOT_MENTION_MARKER" {
			return "#"
		}
		return ""
	}); err == nil {
		t.Fatalf("expected error for invalid MANTIS_PILOT_MENTION_MARKER")
	}

	// ExtractMentionSpans edge cases.
	text := "foo.@alice `unclosed @bob \\@carol \\\\@dave \\\\\\@erin https://example.com/@frank/x mail@example.com @grace@else"
	spans := issues.ExtractMentionSpans(text, '@')
	var got []string
	for _, s := range spans {
		got = append(got, s.Username)
		if text[s.Start:s.End] != "@"+s.Username {
			t.Fatalf("span %+v does not match slice %q", s, text[s.Start:s.End])
		}
	}
	want := []string{"alice", "bob", "dave"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractMentionSpans = %v, want %v", got, want)
	}
}

func TestStopMonitoringIdempotencyAndRowPreservation(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		proj = "94910000-0000-4000-8000-000000000001"
		cat  = "94910000-0000-4000-8000-000000000002"
		issA = "94910000-0000-4000-8000-000000000003"
		issB = "94910000-0000-4000-8000-000000000004"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + proj + `', 'StopIdem949', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + cat + `', '` + proj + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + proj + `', 'alice', 25), ('` + proj + `', 'bob', 55), ('` + proj + `', 'carol', 25)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issA + `', '` + proj + `', '` + cat + `', 'alice', 'Issue A', 'd', '', '', 'new', 'open', 'public'),
			('` + issB + `', '` + proj + `', '` + cat + `', 'bob', 'Issue B', 'd', '', '', 'new', 'open', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed stop idempotency: %v", err)
		}
	}

	profiles := tagTestProfiles{"alice": "alice", "bob": "bob", "carol": "carol"}
	reader := NewIssueReader(pool, projectstore.New(pool), profiles)

	if err := reader.StartMonitoring(ctx, "alice", "alice", issA); err != nil {
		t.Fatalf("StartMonitoring alice on issA: %v", err)
	}
	if err := reader.StartMonitoring(ctx, "bob", "carol", issA); err != nil {
		t.Fatalf("StartMonitoring carol on issA: %v", err)
	}
	if err := reader.StartMonitoring(ctx, "bob", "bob", issB); err != nil {
		t.Fatalf("StartMonitoring bob on issB: %v", err)
	}

	if err := reader.StopMonitoring(ctx, "bob", "carol", issA); err != nil {
		t.Fatalf("first StopMonitoring carol on issA: %v", err)
	}
	if err := reader.StopMonitoring(ctx, "bob", "carol", issA); err != nil {
		t.Fatalf("second StopMonitoring carol on issA (idempotent): %v", err)
	}

	listA, err := reader.ListMonitors(ctx, "bob", issA)
	if err != nil || len(listA) != 1 || listA[0].ActorID != "alice" {
		t.Fatalf("issA monitors = %+v, err=%v, want [alice]", listA, err)
	}
	listB, err := reader.ListMonitors(ctx, "bob", issB)
	if err != nil || len(listB) != 1 || listB[0].ActorID != "bob" {
		t.Fatalf("issB monitors = %+v, err=%v, want [bob]", listB, err)
	}

	var removedEvents, removedHistory int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_monitor_events WHERE issue_id=$1::uuid AND target_actor_id='carol' AND action='removed'`, issA).Scan(&removedEvents); err != nil {
		t.Fatalf("query issue_monitor_events: %v", err)
	}
	if removedEvents != 1 {
		t.Fatalf("removedEvents = %d, want 1", removedEvents)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='monitor_removed'`, issA).Scan(&removedHistory); err != nil {
		t.Fatalf("query issue_history: %v", err)
	}
	if removedHistory != 1 {
		t.Fatalf("removedHistory = %d, want 1", removedHistory)
	}
}

func TestConcurrentStartMonitoring(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		proj = "94920000-0000-4000-8000-000000000001"
		cat  = "94920000-0000-4000-8000-000000000002"
		iss  = "94920000-0000-4000-8000-000000000003"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + proj + `', 'ConcStart949', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + cat + `', '` + proj + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + proj + `', 'alice', 25)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + iss + `', '` + proj + `', '` + cat + `', 'alice', 'Concurrent', 'd', '', '', 'new', 'open', 'public')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed concurrent StartMonitoring: %v", err)
		}
	}

	profiles := tagTestProfiles{"alice": "alice"}
	reader := NewIssueReader(pool, projectstore.New(pool), profiles)

	const workers = 6
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- reader.StartMonitoring(ctx, "alice", "alice", iss)
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent StartMonitoring error: %v", err)
		}
	}

	var monitorCount, eventCount, historyCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_monitors WHERE issue_id=$1::uuid`, iss).Scan(&monitorCount); err != nil {
		t.Fatalf("count issue_monitors: %v", err)
	}
	if monitorCount != 1 {
		t.Fatalf("issue_monitors count = %d, want 1", monitorCount)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_monitor_events WHERE issue_id=$1::uuid AND action='added'`, iss).Scan(&eventCount); err != nil {
		t.Fatalf("count issue_monitor_events: %v", err)
	}
	if eventCount != 1 {
		t.Fatalf("issue_monitor_events count = %d, want 1", eventCount)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='monitor_added'`, iss).Scan(&historyCount); err != nil {
		t.Fatalf("count issue_history: %v", err)
	}
	if historyCount != 1 {
		t.Fatalf("issue_history count = %d, want 1", historyCount)
	}
}
