CREATE UNIQUE INDEX project_categories_project_name_uidx
    ON project_categories (project_id, name);

CREATE TABLE project_versions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL REFERENCES projects(id),
    name text NOT NULL,
    released boolean NOT NULL DEFAULT false,
    retired boolean NOT NULL DEFAULT false,
    UNIQUE (project_id, name)
);

CREATE TABLE custom_fields (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name text NOT NULL UNIQUE,
    field_type text NOT NULL CHECK (field_type IN ('string', 'numeric', 'enum')),
    retired boolean NOT NULL DEFAULT false
);

CREATE TABLE project_custom_fields (
    project_id uuid NOT NULL REFERENCES projects(id),
    field_id uuid NOT NULL REFERENCES custom_fields(id),
    sequence integer NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, field_id)
);

CREATE TABLE issue_custom_field_values (
    issue_id uuid NOT NULL REFERENCES issues(id),
    field_id uuid NOT NULL REFERENCES custom_fields(id),
    field_value text NOT NULL,
    PRIMARY KEY (issue_id, field_id)
);
