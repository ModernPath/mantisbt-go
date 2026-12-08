CREATE TABLE issue_monitor_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    monitor_threshold smallint NOT NULL DEFAULT 25,
    manage_monitors_threshold smallint NOT NULL DEFAULT 55,
    add_monitors_threshold smallint NOT NULL DEFAULT 55,
    remove_monitors_threshold smallint NOT NULL DEFAULT 55,
    list_monitors_threshold smallint NOT NULL DEFAULT 55
);

CREATE TABLE issue_monitor_events (
    id bigserial PRIMARY KEY,
    issue_id uuid NOT NULL REFERENCES issues(id),
    actor_id text NOT NULL,
    target_actor_id text NOT NULL,
    action text NOT NULL CHECK (action IN ('added', 'removed')),
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE TABLE issue_mentions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues(id),
    note_id uuid REFERENCES issue_notes(id),
    actor_id text NOT NULL,
    mentioned_actor_id text NOT NULL,
    source_kind text NOT NULL CHECK (source_kind IN ('issue', 'note')),
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);

CREATE UNIQUE INDEX issue_mentions_unique_issue_idx
    ON issue_mentions (issue_id, mentioned_actor_id) WHERE note_id IS NULL;
CREATE UNIQUE INDEX issue_mentions_unique_note_idx
    ON issue_mentions (note_id, mentioned_actor_id) WHERE note_id IS NOT NULL;
