CREATE TABLE tag_definitions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL,
    normalized_name text NOT NULL UNIQUE,
    description text NOT NULL DEFAULT '',
    created_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT current_timestamp,
    retired_at timestamptz,
    retired_by text
);

CREATE TABLE issue_tag_associations (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues(id),
    tag_id uuid NOT NULL REFERENCES tag_definitions(id),
    attached_by text NOT NULL,
    attached_at timestamptz NOT NULL DEFAULT current_timestamp,
    UNIQUE (issue_id, tag_id)
);

CREATE INDEX issue_tag_associations_tag_idx ON issue_tag_associations (tag_id, issue_id);

CREATE TABLE issue_tag_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    attach_threshold smallint NOT NULL DEFAULT 25,
    detach_threshold smallint NOT NULL DEFAULT 55,
    detach_own_threshold smallint NOT NULL DEFAULT 25,
    create_threshold smallint NOT NULL DEFAULT 25,
    manage_threshold smallint NOT NULL DEFAULT 70
);

CREATE TABLE issue_tag_events (
    id bigserial PRIMARY KEY,
    issue_id uuid NOT NULL REFERENCES issues(id),
    tag_id uuid NOT NULL REFERENCES tag_definitions(id),
    actor_id text NOT NULL,
    event_type text NOT NULL,
    previous_name text NOT NULL DEFAULT '',
    new_name text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT current_timestamp
);
