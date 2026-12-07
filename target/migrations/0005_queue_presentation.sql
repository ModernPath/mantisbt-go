ALTER TABLE issues
    ADD COLUMN sticky boolean NOT NULL DEFAULT false,
    ADD COLUMN updated_at timestamptz;

UPDATE issues SET updated_at = created_at;

ALTER TABLE issues
    ALTER COLUMN updated_at SET DEFAULT current_timestamp,
    ALTER COLUMN updated_at SET NOT NULL;

CREATE TABLE reporting_queue_settings (
    actor_id text NOT NULL,
    project_id uuid REFERENCES projects(id),
    columns text[] NOT NULL DEFAULT ARRAY['id', 'summary', 'project', 'status'],
    sticky_enabled boolean NOT NULL DEFAULT false,
    refresh_minutes integer NOT NULL DEFAULT 0 CHECK (refresh_minutes >= 0),
    UNIQUE NULLS NOT DISTINCT (actor_id, project_id)
);
