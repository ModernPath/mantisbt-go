CREATE TABLE email_queue (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    recipient_actor_id text NOT NULL,
    recipient_email text NOT NULL DEFAULT '',
    subject text NOT NULL,
    body text NOT NULL,
    event_kind text NOT NULL CHECK (event_kind IN ('monitor', 'mention', 'reminder', 'test')),
    issue_id uuid REFERENCES issues(id),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts int NOT NULL DEFAULT 0,
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    sent_at timestamptz
);

CREATE INDEX email_queue_status_created_idx ON email_queue (status, created_at);

CREATE TABLE issue_reminders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues(id),
    sender_actor_id text NOT NULL,
    recipient_actor_id text NOT NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE INDEX issue_reminders_issue_created_idx ON issue_reminders (issue_id, created_at);
