package operations

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrForbidden indicates the actor lacks the required site_administrator role.
	ErrForbidden = errors.New("forbidden")
	// ErrInvalidEmail indicates a missing or malformed email address.
	ErrInvalidEmail = errors.New("invalid email address")
)

// MailTransport delivers outbound email messages.
type MailTransport interface {
	Send(ctx context.Context, to, subject, body string) error
}

// MailQueueService processes queued outbound emails and supports admin test sends and stats.
type MailQueueService struct {
	pool      *pgxpool.Pool
	transport MailTransport
}

// NewMailQueueService constructs a MailQueueService backed by pool and transport.
func NewMailQueueService(pool *pgxpool.Pool, transport MailTransport) *MailQueueService {
	return &MailQueueService{
		pool:      pool,
		transport: transport,
	}
}

type queuedEmail struct {
	id             string
	recipientEmail string
	subject        string
	body           string
}

// ProcessPending claims up to limit pending rows from email_queue using FOR UPDATE SKIP LOCKED,
// sends each via transport, and updates its status to 'sent' or 'failed'.
func (s *MailQueueService) ProcessPending(ctx context.Context, limit int) (sent, failed int, err error) {
	if s.pool == nil || s.transport == nil {
		return 0, 0, errors.New("mail queue service is not configured")
	}
	if limit <= 0 {
		return 0, 0, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT id::text, recipient_email, subject, body
		FROM email_queue
		WHERE status = 'pending'
		ORDER BY created_at
		LIMIT $1
		FOR UPDATE SKIP LOCKED
	`, limit)
	if err != nil {
		return 0, 0, err
	}

	var batch []queuedEmail
	for rows.Next() {
		var item queuedEmail
		if err := rows.Scan(&item.id, &item.recipientEmail, &item.subject, &item.body); err != nil {
			rows.Close()
			return 0, 0, err
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	for _, item := range batch {
		if sendErr := s.transport.Send(ctx, item.recipientEmail, item.subject, item.body); sendErr != nil {
			if _, err := tx.Exec(ctx, `
				UPDATE email_queue
				SET status = 'failed',
				    attempts = attempts + 1,
				    last_error = $2
				WHERE id::text = $1
			`, item.id, sendErr.Error()); err != nil {
				return 0, 0, err
			}
			failed++
			continue
		}

		if _, err := tx.Exec(ctx, `
			UPDATE email_queue
			SET status = 'sent',
			    sent_at = current_timestamp
			WHERE id::text = $1
		`, item.id); err != nil {
			return 0, 0, err
		}
		sent++
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return sent, failed, nil
}

// SendTestEmail verifies actor has site_administrator in site_roles, validates to,
// sends a test email via transport, and records an audit row in email_queue.
func (s *MailQueueService) SendTestEmail(ctx context.Context, actor, to string) error {
	if s.pool == nil || s.transport == nil {
		return errors.New("mail queue service is not configured")
	}
	if err := s.requireSiteAdmin(ctx, actor); err != nil {
		return err
	}

	recipient := strings.TrimSpace(to)
	if recipient == "" || !strings.Contains(recipient, "@") {
		return ErrInvalidEmail
	}

	const subject = "MantisBT Test Email"
	const body = "This is a test email from MantisBT."

	if err := s.transport.Send(ctx, recipient, subject, body); err != nil {
		return err
	}

	_, err := s.pool.Exec(ctx, `
		INSERT INTO email_queue (recipient_actor_id, recipient_email, subject, body, event_kind, status, sent_at)
		VALUES ($1, $2, $3, $4, 'test', 'sent', current_timestamp)
	`, actor, recipient, subject, body)
	return err
}

// QueueStats returns the counts of pending, sent, and failed rows in email_queue
// for a site_administrator actor.
func (s *MailQueueService) QueueStats(ctx context.Context, actor string) (pending, sent, failed int, err error) {
	if s.pool == nil {
		return 0, 0, 0, errors.New("mail queue service is not configured")
	}
	if err := s.requireSiteAdmin(ctx, actor); err != nil {
		return 0, 0, 0, err
	}

	err = s.pool.QueryRow(ctx, `
		SELECT
			COUNT(*) FILTER (WHERE status = 'pending'),
			COUNT(*) FILTER (WHERE status = 'sent'),
			COUNT(*) FILTER (WHERE status = 'failed')
		FROM email_queue
	`).Scan(&pending, &sent, &failed)
	if err != nil {
		return 0, 0, 0, err
	}
	return pending, sent, failed, nil
}

func (s *MailQueueService) requireSiteAdmin(ctx context.Context, actor string) error {
	if strings.TrimSpace(actor) == "" {
		return ErrForbidden
	}
	var isAdmin bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM site_roles
			WHERE actor_id = $1 AND site_role = 'site_administrator'
		)
	`, actor).Scan(&isAdmin)
	if err != nil {
		return err
	}
	if !isAdmin {
		return ErrForbidden
	}
	return nil
}
