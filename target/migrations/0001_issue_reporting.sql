CREATE TABLE issues (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL,
    category_id uuid NOT NULL,
    reporter_id text NOT NULL,
    summary text NOT NULL,
    description text NOT NULL,
    steps text NOT NULL,
    additional_information text NOT NULL,
    status text NOT NULL,
    resolution text NOT NULL,
    visibility text NOT NULL,
    assignee_id text,
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE TABLE issue_history (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_id uuid NOT NULL REFERENCES issues (id),
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE TABLE issue_submission_receipts (
    actor_id text NOT NULL,
    project_id uuid NOT NULL,
    submission_key text NOT NULL,
    fingerprint bytea NOT NULL,
    issue_id uuid NOT NULL REFERENCES issues (id),
    PRIMARY KEY (actor_id, project_id, submission_key)
);
