CREATE TABLE project_lifecycle_field_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    policy_verified boolean NOT NULL DEFAULT false
);

CREATE TABLE project_lifecycle_field_definitions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id uuid NOT NULL REFERENCES projects(id),
    field_key text NOT NULL CHECK (field_key <> ''),
    label text NOT NULL CHECK (label <> ''),
    field_type text NOT NULL CHECK (field_type IN ('string', 'integer', 'enum')),
    required_on_resolve boolean NOT NULL DEFAULT false,
    required_on_close boolean NOT NULL DEFAULT false,
    min_length int CHECK (min_length IS NULL OR (min_length >= 0 AND min_length <= 255)),
    max_length int CHECK (max_length IS NULL OR (max_length >= 1 AND max_length <= 255)),
    enum_options jsonb NOT NULL DEFAULT '[]'::jsonb,
    read_threshold smallint NOT NULL DEFAULT 10 CHECK (read_threshold IN (10,25,40,55,70)),
    write_threshold smallint NOT NULL DEFAULT 25 CHECK (write_threshold IN (10,25,40,55,70)),
    policy_verified boolean NOT NULL DEFAULT true,
    retired_at timestamptz,
    legacy_field_id integer UNIQUE CHECK (legacy_field_id IS NULL OR legacy_field_id > 0),
    UNIQUE (project_id, field_key),
    CHECK (min_length IS NULL OR max_length IS NULL OR min_length <= max_length)
);

CREATE TABLE issue_lifecycle_field_values (
    issue_id uuid NOT NULL REFERENCES issues(id),
    field_id uuid NOT NULL REFERENCES project_lifecycle_field_definitions(id),
    value_text text NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT current_timestamp,
    PRIMARY KEY (issue_id, field_id)
);
