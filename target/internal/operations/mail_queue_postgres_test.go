package operations_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/operations"
	"mantisbtmodern.local/pilot/migrations"
)

type recordedEmail struct {
	to      string
	subject string
	body    string
}

type stubMailTransport struct {
	mu     sync.Mutex
	sent   []recordedEmail
	failTo map[string]error
}

func (t *stubMailTransport) Send(_ context.Context, to, subject, body string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.failTo[to]; err != nil {
		return err
	}
	t.sent = append(t.sent, recordedEmail{to: to, subject: subject, body: body})
	return nil
}

func (t *stubMailTransport) snapshot() []recordedEmail {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]recordedEmail, len(t.sent))
	copy(out, t.sent)
	return out
}

func openMailQueueTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MANTIS_TEST_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("MANTIS_PILOT_PG_DSN")
	}
	if dsn == "" {
		t.Skip("MANTIS_TEST_DATABASE_URL / MANTIS_PILOT_PG_DSN not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public;`); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	pkg, err := migrations.Load()
	if err != nil {
		t.Fatalf("migrations.Load: %v", err)
	}
	for _, step := range pkg.Steps {
		if _, err := pool.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply %s: %v", step.Name, err)
		}
	}
	return pool
}

func TestMailQueueProcessPendingAndSkipLocked(t *testing.T) {
	pool := openMailQueueTestPool(t)
	ctx := context.Background()

	for _, stmt := range []string{
		`INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status, created_at)
		 VALUES ('u1', 'ok1@example.com', 'S1', 'B1', 'issue_created', 'pending', current_timestamp - interval '3 minutes')`,
		`INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status, created_at)
		 VALUES ('u2', 'fail@example.com', 'S2', 'B2', 'issue_updated', 'pending', current_timestamp - interval '2 minutes')`,
		`INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status, created_at)
		 VALUES ('u3', 'ok2@example.com', 'S3', 'B3', 'issue_note', 'pending', current_timestamp - interval '1 minute')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed email_queue: %v", err)
		}
	}

	transport := &stubMailTransport{
		failTo: map[string]error{
			"fail@example.com": errors.New("smtp timeout"),
		},
	}
	svc := operations.NewMailQueueService(pool, transport)

	// Hold a row-level lock on ok1@example.com to verify FOR UPDATE SKIP LOCKED skips it.
	lockTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin lock tx: %v", err)
	}
	defer lockTx.Rollback(ctx)

	var lockedID string
	if err := lockTx.QueryRow(ctx, `SELECT id::text FROM email_queue WHERE recipient_email = 'ok1@example.com' FOR UPDATE`).Scan(&lockedID); err != nil {
		t.Fatalf("lock ok1 row: %v", err)
	}

	sent, failed, err := svc.ProcessPending(ctx, 10)
	if err != nil {
		t.Fatalf("ProcessPending (with lock): %v", err)
	}
	if sent != 1 || failed != 1 {
		t.Fatalf("got sent=%d failed=%d, want sent=1 failed=1", sent, failed)
	}

	var failStatus, failErr string
	var failAttempts int
	if err := pool.QueryRow(ctx, `
		SELECT status, attempts, COALESCE(last_error, '')
		FROM email_queue
		WHERE recipient_email = 'fail@example.com'
	`).Scan(&failStatus, &failAttempts, &failErr); err != nil {
		t.Fatalf("query failed row: %v", err)
	}
	if failStatus != "failed" || failAttempts != 1 || failErr != "smtp timeout" {
		t.Fatalf("failed row = (%q, %d, %q), want ('failed', 1, 'smtp timeout')", failStatus, failAttempts, failErr)
	}

	var ok2Status string
	var ok2SentAt *time.Time
	if err := pool.QueryRow(ctx, `
		SELECT status, sent_at
		FROM email_queue
		WHERE recipient_email = 'ok2@example.com'
	`).Scan(&ok2Status, &ok2SentAt); err != nil {
		t.Fatalf("query ok2 row: %v", err)
	}
	if ok2Status != "sent" || ok2SentAt == nil {
		t.Fatalf("ok2 row = (%q, %v), want ('sent', non-nil sent_at)", ok2Status, ok2SentAt)
	}

	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("release lock tx: %v", err)
	}

	// Now ok1@example.com is unlocked and should be processed.
	sent, failed, err = svc.ProcessPending(ctx, 10)
	if err != nil {
		t.Fatalf("ProcessPending (after unlock): %v", err)
	}
	if sent != 1 || failed != 0 {
		t.Fatalf("after unlock: got sent=%d failed=%d, want sent=1 failed=0", sent, failed)
	}

	if got := len(transport.snapshot()); got != 2 {
		t.Fatalf("transport sent count = %d, want 2", got)
	}
}

func TestMailQueueSendTestEmailAndQueueStats(t *testing.T) {
	pool := openMailQueueTestPool(t)
	ctx := context.Background()

	for _, stmt := range []string{
		`INSERT INTO site_roles (actor_id, site_role) VALUES ('admin-1', 'site_administrator')`,
		`INSERT INTO site_roles (actor_id, site_role) VALUES ('mgr-1', 'site_manager')`,
		`INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status)
		 VALUES ('u1', 'p@example.com', 'Pending', 'Body', 'issue_created', 'pending')`,
		`INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status, attempts, last_error)
		 VALUES ('u2', 'f@example.com', 'Failed', 'Body', 'issue_created', 'failed', 1, 'err')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}

	transport := &stubMailTransport{}
	svc := operations.NewMailQueueService(pool, transport)

	// Non-admin actors are denied.
	for _, actor := range []string{"mgr-1", "unknown-user", ""} {
		if err := svc.SendTestEmail(ctx, actor, "ops@example.com"); !errors.Is(err, operations.ErrForbidden) {
			t.Fatalf("SendTestEmail(%q) err = %v, want ErrForbidden", actor, err)
		}
		if _, _, _, err := svc.QueueStats(ctx, actor); !errors.Is(err, operations.ErrForbidden) {
			t.Fatalf("QueueStats(%q) err = %v, want ErrForbidden", actor, err)
		}
	}

	// Invalid email addresses are rejected.
	for _, bad := range []string{"", "   ", "not-an-email"} {
		if err := svc.SendTestEmail(ctx, "admin-1", bad); !errors.Is(err, operations.ErrInvalidEmail) {
			t.Fatalf("SendTestEmail(%q) err = %v, want ErrInvalidEmail", bad, err)
		}
	}

	// Admin can send a test email and it records an audit row.
	if err := svc.SendTestEmail(ctx, "admin-1", "ops@example.com"); err != nil {
		t.Fatalf("SendTestEmail(admin-1): %v", err)
	}
	if got := transport.snapshot(); len(got) != 1 || got[0].to != "ops@example.com" {
		t.Fatalf("transport.snapshot() = %+v, want 1 email to ops@example.com", got)
	}

	var eventKind, status string
	var sentAt *time.Time
	if err := pool.QueryRow(ctx, `
		SELECT event_kind, status, sent_at
		FROM email_queue
		WHERE recipient_email = 'ops@example.com'
	`).Scan(&eventKind, &status, &sentAt); err != nil {
		t.Fatalf("query audit row: %v", err)
	}
	if eventKind != "test" || status != "sent" || sentAt == nil {
		t.Fatalf("audit row = (%q, %q, %v), want ('test', 'sent', non-nil sent_at)", eventKind, status, sentAt)
	}

	pending, sent, failed, err := svc.QueueStats(ctx, "admin-1")
	if err != nil {
		t.Fatalf("QueueStats(admin-1): %v", err)
	}
	if pending != 1 || sent != 1 || failed != 1 {
		t.Fatalf("QueueStats = (%d, %d, %d), want (1, 1, 1)", pending, sent, failed)
	}
}
