package postgres

import (
	"context"
	"errors"
	"slices"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestDeliveryAndRemindersPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projPub  = "95000000-0000-4000-8000-000000000001"
		projPriv = "95000000-0000-4000-8000-000000000002"
		catPub   = "95000000-0000-4000-8000-000000000003"
		catPriv  = "95000000-0000-4000-8000-000000000004"
		issPub   = "95000000-0000-4000-8000-000000000005"
		issPriv  = "95000000-0000-4000-8000-000000000006"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projPub + `', 'Pub950', true, true), ('` + projPriv + `', 'Priv950', true, false)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catPub + `', '` + projPub + `', 'C1', true), ('` + catPriv + `', '` + projPriv + `', 'C2', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projPub + `', 'alice', 25), ('` + projPub + `', 'bob', 55), ('` + projPub + `', 'carol', 25), ('` + projPriv + `', 'bob', 55), ('` + projPriv + `', 'carol', 25)`,
		`INSERT INTO project_issue_read_policies (project_id, read_threshold, private_threshold, limited_threshold, limited_mode) VALUES ('` + projPriv + `', 25, 55, 25, 'none')`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issPub + `', '` + projPub + `', '` + catPub + `', 'alice', 'Pub950', 'd', '', '', 'new', 'open', 'public'),
			('` + issPriv + `', '` + projPriv + `', '` + catPriv + `', 'bob', 'Priv950', 'd', '', '', 'new', 'open', 'private')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed delivery: %v", err)
		}
	}

	profiles := tagTestProfiles{"alice": "alice", "bob": "bob", "carol": "carol", "outsider": "outsider"}
	reader := NewIssueReader(pool, projectstore.New(pool), profiles)

	// 1. Forbidden reporter (<55) cannot send reminder.
	if err := reader.EnqueueReminder(ctx, "alice", issPub, []string{"bob"}, "please review"); !errors.Is(err, issues.ErrReminderForbidden) {
		t.Fatalf("expected ErrReminderForbidden for reporter, got %v", err)
	}

	// 2. Authorized developer (>=55) sends reminder; unauthorized recipient ('outsider' on private issue) is filtered; duplicates are deduplicated.
	if err := reader.EnqueueReminder(ctx, "bob", issPriv, []string{"carol", "outsider", "carol"}, "check private issue"); err != nil {
		t.Fatalf("bob EnqueueReminder on issPriv: %v", err)
	}

	var remRecipients []string
	rows, err := pool.Query(ctx, `SELECT recipient_actor_id FROM issue_reminders WHERE issue_id=$1::uuid ORDER BY recipient_actor_id`, issPriv)
	if err != nil {
		t.Fatalf("query issue_reminders: %v", err)
	}
	for rows.Next() {
		var rec string
		if err := rows.Scan(&rec); err != nil {
			rows.Close()
			t.Fatalf("scan issue_reminders: %v", err)
		}
		remRecipients = append(remRecipients, rec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("rows issue_reminders: %v", err)
	}
	// On issPriv (visibility='private'), carol has role 25 (< default private_threshold 55), so carol cannot read issPriv!
	// Wait: let's verify carol's access or give carol developer on projPriv if we want carol authorized.
	// Here both carol (role 25 < 55 on private issue) and outsider (no access to private project) are unauthorized,
	// so let's also test with an authorized recipient ('bob' or another developer) in the same call or a separate one.
	if len(remRecipients) != 0 {
		t.Fatalf("expected 0 reminders when no recipient can read private issue, got %v", remRecipients)
	}

	// Grant carol developer (55) on projPriv so carol can read private issPriv, while outsider remains unauthorized.
	if _, err := pool.Exec(ctx, `UPDATE project_members SET role_level=55 WHERE project_id=$1::uuid AND actor_id='carol'`, projPriv); err != nil {
		t.Fatalf("promote carol on projPriv: %v", err)
	}
	if err := reader.EnqueueReminder(ctx, "bob", issPriv, []string{"carol", "outsider", "carol"}, "check private issue"); err != nil {
		t.Fatalf("bob EnqueueReminder on issPriv with authorized carol: %v", err)
	}

	remRecipients = nil
	rows, err = pool.Query(ctx, `SELECT recipient_actor_id FROM issue_reminders WHERE issue_id=$1::uuid ORDER BY recipient_actor_id`, issPriv)
	if err != nil {
		t.Fatalf("query issue_reminders: %v", err)
	}
	for rows.Next() {
		var rec string
		if err := rows.Scan(&rec); err != nil {
			rows.Close()
			t.Fatalf("scan issue_reminders: %v", err)
		}
		remRecipients = append(remRecipients, rec)
	}
	rows.Close()
	if !slices.Equal(remRecipients, []string{"carol"}) {
		t.Fatalf("issue_reminders recipients = %v, want [carol]", remRecipients)
	}

	var queueCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM email_queue WHERE issue_id=$1::uuid AND event_kind='reminder' AND status='pending'`, issPriv).Scan(&queueCount); err != nil {
		t.Fatalf("query email_queue reminder count: %v", err)
	}
	if queueCount != 1 {
		t.Fatalf("email_queue reminder count = %d, want 1", queueCount)
	}

	var histCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id=$1::uuid AND event_type='reminder_sent' AND actor_id='bob'`, issPriv).Scan(&histCount); err != nil {
		t.Fatalf("query issue_history reminder_sent: %v", err)
	}
	if histCount != 1 {
		t.Fatalf("issue_history reminder_sent count = %d, want 1", histCount)
	}

	// 3. History failure rolls back both issue_reminders and email_queue atomically.
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION fail_reminder_history() RETURNS trigger AS $$ BEGIN IF NEW.event_type = 'reminder_sent' THEN RAISE EXCEPTION 'history failure'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql;
		CREATE TRIGGER trg_fail_reminder_history BEFORE INSERT ON issue_history FOR EACH ROW EXECUTE FUNCTION fail_reminder_history();`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if err := reader.EnqueueReminder(ctx, "bob", issPub, []string{"alice", "carol"}, "rollback test"); err == nil {
		t.Fatalf("expected error from history trigger")
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER trg_fail_reminder_history ON issue_history; DROP FUNCTION fail_reminder_history();`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}

	var pubRemCount, pubQueueCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_reminders WHERE issue_id=$1::uuid`, issPub).Scan(&pubRemCount); err != nil {
		t.Fatalf("query issPub reminders: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM email_queue WHERE issue_id=$1::uuid`, issPub).Scan(&pubQueueCount); err != nil {
		t.Fatalf("query issPub email_queue: %v", err)
	}
	if pubRemCount != 0 || pubQueueCount != 0 {
		t.Fatalf("expected rollback on issPub, got reminders=%d queue=%d", pubRemCount, pubQueueCount)
	}

	// 4. EnqueueNotificationDeliveries: excludes actor, filters unauthorized, deduplicates.
	if err := reader.EnqueueNotificationDeliveries(ctx, issPriv, "bob", "mention", "Mentioned", "hi @carol", []string{"bob", "carol", "alice", "carol", "outsider"}); err != nil {
		t.Fatalf("EnqueueNotificationDeliveries: %v", err)
	}

	var notifRecipients []string
	rows, err = pool.Query(ctx, `SELECT recipient_actor_id FROM email_queue WHERE issue_id=$1::uuid AND event_kind='mention' ORDER BY recipient_actor_id`, issPriv)
	if err != nil {
		t.Fatalf("query email_queue mention: %v", err)
	}
	for rows.Next() {
		var rec string
		if err := rows.Scan(&rec); err != nil {
			rows.Close()
			t.Fatalf("scan email_queue mention: %v", err)
		}
		notifRecipients = append(notifRecipients, rec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("rows email_queue mention: %v", err)
	}
	if !slices.Equal(notifRecipients, []string{"carol"}) {
		t.Fatalf("mention email_queue recipients = %v, want [carol]", notifRecipients)
	}
}
