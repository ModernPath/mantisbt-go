-- Version 1 schema from the issue reporting pilot at 6e56ee8, with its
-- recorded SQL digest and synthetic data. Keep this independent of the
-- current migration package so an incompatible edit fails the upgrade test.
CREATE TABLE schema_migrations (
    version integer PRIMARY KEY CHECK (version > 0),
    name text NOT NULL,
    checksum text NOT NULL
);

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

INSERT INTO schema_migrations (version, name, checksum) VALUES (
    1, '0001_issue_reporting.sql',
    '173fb954e4451cda5748b86b622556b2097b2396226ac365c4c4381305c03fc8'
);

INSERT INTO issues (
    id, project_id, category_id, reporter_id, summary, description, steps,
    additional_information, status, resolution, visibility, assignee_id, created_at
) VALUES (
    '0c69e7fe-011c-4da9-be54-cd5d999ec157', 'c5b40f31-99ac-4c79-b3f0-7112d0b77a82',
    '075f22f7-3f53-4c50-a1af-43d6fda326e0', 'fixture', 'Original issue',
    'Original description', 'Original steps', 'Original additional information',
    'new', 'open', 'public', 'fixture-assignee', '2026-01-02T03:04:05Z'
);

INSERT INTO issue_history (issue_id, actor_id, event_type, created_at) VALUES (
    '0c69e7fe-011c-4da9-be54-cd5d999ec157', 'fixture', 'created', '2026-01-02T03:04:06Z'
);

INSERT INTO issue_submission_receipts (actor_id, project_id, submission_key, fingerprint, issue_id) VALUES (
    'fixture', 'c5b40f31-99ac-4c79-b3f0-7112d0b77a82', 'first', '\x00010203',
    '0c69e7fe-011c-4da9-be54-cd5d999ec157'
);
