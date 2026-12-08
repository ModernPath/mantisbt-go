package issues

import (
	"errors"
	"time"
)

var (
	ErrReminderForbidden = errors.New("reminder operation forbidden")
	ErrInvalidReminder   = errors.New("invalid reminder")
)

type Reminder struct {
	ID               string    `json:"id"`
	IssueID          string    `json:"issue_id"`
	SenderActorID    string    `json:"sender_actor_id"`
	RecipientActorID string    `json:"recipient_actor_id"`
	Body             string    `json:"body"`
	CreatedAt        time.Time `json:"created_at"`
}

type QueuedEmail struct {
	ID               string     `json:"id"`
	RecipientActorID string     `json:"recipient_actor_id"`
	RecipientEmail   string     `json:"recipient_email"`
	Subject          string     `json:"subject"`
	Body             string     `json:"body"`
	EventKind        string     `json:"event_kind"`
	IssueID          *string    `json:"issue_id,omitempty"`
	Status           string     `json:"status"`
	Attempts         int        `json:"attempts"`
	LastError        string     `json:"last_error"`
	CreatedAt        time.Time  `json:"created_at"`
	SentAt           *time.Time `json:"sent_at,omitempty"`
}
