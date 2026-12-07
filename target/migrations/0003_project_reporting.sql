ALTER TABLE projects
    ADD COLUMN initial_status text,
    ADD COLUMN initial_resolution text,
    ADD COLUMN initial_visibility text,
    ADD CONSTRAINT project_reporting_defaults CHECK (
        (initial_status IS NULL AND initial_resolution IS NULL AND initial_visibility IS NULL)
        OR (NULLIF(initial_status, '') IS NOT NULL AND NULLIF(initial_resolution, '') IS NOT NULL
            AND NULLIF(initial_visibility, '') IS NOT NULL)
    );

CREATE TABLE project_categories (
    id uuid PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES projects(id),
    name text NOT NULL,
    enabled boolean NOT NULL,
    default_handler_id text
);

CREATE INDEX project_categories_lookup ON project_categories (project_id);
