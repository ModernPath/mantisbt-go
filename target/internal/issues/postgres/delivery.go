package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

func (r *IssueReader) canReadIssueTx(ctx context.Context, tx pgx.Tx, actorID, issueID string) (bool, error) {
	cte, args, err := r.AuthorizedIssues(ctx, tx, actorID, "", issues.ReadDetail)
	if err != nil {
		return false, err
	}
	var role *projects.Role
	err = tx.QueryRow(ctx, cte+` SELECT read_role FROM authorized_issues WHERE id=$4::uuid`, append(args, issueID)...).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return role != nil, nil
}

// EnqueueReminder locks the issue for write, enforces Developer (>=55) role for
// the sender, reauthorizes each recipient via AuthorizedIssues, deduplicates,
// and atomically records issue_reminders, email_queue ('reminder'), and
// issue_history ('reminder_sent').
func (r *IssueReader) EnqueueReminder(ctx context.Context, actor, issueID string, recipients []string, body string) error {
	if actor == "" || !issues.ValidID(issueID) {
		return issues.ErrIssueUnavailable
	}
	if strings.TrimSpace(body) == "" {
		return issues.ErrInvalidReminder
	}
	hasRecipient := false
	for _, rec := range recipients {
		if strings.TrimSpace(rec) != "" {
			hasRecipient = true
			break
		}
	}
	if !hasRecipient {
		return issues.ErrInvalidReminder
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackNoteTransaction(tx)

	state, err := r.lockIssueWrite(ctx, tx, actor, issueID, "")
	if err != nil {
		return err
	}
	if state.role == nil || *state.role < projects.Developer {
		return issues.ErrReminderForbidden
	}

	subject := "Issue reminder"
	if strings.TrimSpace(state.summary) != "" {
		subject = fmt.Sprintf("Reminder: %s", state.summary)
	}

	seen := make(map[string]struct{}, len(recipients))
	enqueued := 0
	for _, rec := range recipients {
		rec = strings.TrimSpace(rec)
		if rec == "" {
			continue
		}
		if _, dup := seen[rec]; dup {
			continue
		}
		seen[rec] = struct{}{}

		ok, err := r.canReadIssueTx(ctx, tx, rec, issueID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}

		if _, err := tx.Exec(ctx, `INSERT INTO issue_reminders (issue_id, sender_actor_id, recipient_actor_id, body)
			VALUES ($1::uuid, $2, $3, $4)`, issueID, actor, rec, body); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO email_queue (recipient_actor_id, subject, body, event_kind, issue_id)
			VALUES ($1, $2, $3, 'reminder', $4::uuid)`, rec, subject, body, issueID); err != nil {
			return err
		}
		enqueued++
	}

	if enqueued > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_history (issue_id, actor_id, event_type)
			VALUES ($1::uuid, $2, 'reminder_sent')`, issueID, actor); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// EnqueueNotificationDeliveries reauthorizes each candidate via AuthorizedIssues,
// excludes actor, deduplicates, and inserts email_queue rows.
func (r *IssueReader) EnqueueNotificationDeliveries(ctx context.Context, issueID, actor, eventKind, subject, body string, candidates []string) error {
	if !issues.ValidID(issueID) {
		return issues.ErrIssueUnavailable
	}
	if len(candidates) == 0 {
		return nil
	}

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackNoteTransaction(tx)

	seen := make(map[string]struct{}, len(candidates))
	for _, cand := range candidates {
		cand = strings.TrimSpace(cand)
		if cand == "" || cand == actor {
			continue
		}
		if _, dup := seen[cand]; dup {
			continue
		}
		seen[cand] = struct{}{}

		ok, err := r.canReadIssueTx(ctx, tx, cand, issueID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}

		if _, err := tx.Exec(ctx, `INSERT INTO email_queue (recipient_actor_id, subject, body, event_kind, issue_id)
			VALUES ($1, $2, $3, $4, $5::uuid)`, cand, subject, body, eventKind, issueID); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}
