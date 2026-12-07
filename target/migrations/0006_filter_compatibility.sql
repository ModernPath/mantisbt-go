ALTER TABLE issues
    ADD COLUMN legacy_issue_id integer UNIQUE CHECK (legacy_issue_id > 0),
    ADD COLUMN severity integer NOT NULL DEFAULT 50,
    ADD COLUMN priority integer NOT NULL DEFAULT 30,
    ADD COLUMN projection integer NOT NULL DEFAULT 10,
    ADD COLUMN reproducibility integer NOT NULL DEFAULT 10,
    ADD COLUMN legacy_status integer,
    ADD COLUMN legacy_resolution integer,
    ADD COLUMN build text NOT NULL DEFAULT '',
    ADD COLUMN version text NOT NULL DEFAULT '',
    ADD COLUMN fixed_in_version text NOT NULL DEFAULT '',
    ADD COLUMN target_version text NOT NULL DEFAULT '',
    ADD COLUMN profile_id integer,
    ADD COLUMN platform text NOT NULL DEFAULT '',
    ADD COLUMN os text NOT NULL DEFAULT '',
    ADD COLUMN os_build text NOT NULL DEFAULT '';

ALTER TABLE projects
    ADD COLUMN legacy_project_id integer UNIQUE CHECK (legacy_project_id > 0),
    ADD COLUMN parent_project_id uuid REFERENCES projects(id),
    ADD CONSTRAINT project_is_not_its_parent CHECK (id <> parent_project_id);

CREATE TABLE legacy_actor_aliases (
    legacy_actor_id integer PRIMARY KEY CHECK (legacy_actor_id > 0),
    actor_id text NOT NULL UNIQUE
);

CREATE TABLE issue_notes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues(id),
    legacy_note_id integer UNIQUE CHECK (legacy_note_id > 0),
    author_id text NOT NULL,
    note text NOT NULL,
    visibility text NOT NULL CHECK (visibility IN ('public', 'private'))
);
CREATE INDEX issue_notes_issue ON issue_notes (issue_id);

CREATE TABLE issue_tags (
    legacy_tag_id integer PRIMARY KEY CHECK (legacy_tag_id > 0),
    name text NOT NULL UNIQUE
);
CREATE TABLE issue_tag_links (
    issue_id uuid NOT NULL REFERENCES issues(id),
    legacy_tag_id integer NOT NULL REFERENCES issue_tags(legacy_tag_id),
    PRIMARY KEY (issue_id, legacy_tag_id)
);

CREATE TABLE issue_relationships (
    source_issue_id uuid NOT NULL REFERENCES issues(id),
    target_issue_id uuid NOT NULL REFERENCES issues(id),
    relationship_type integer NOT NULL,
    CHECK (source_issue_id <> target_issue_id),
    PRIMARY KEY (source_issue_id, target_issue_id, relationship_type)
);
CREATE INDEX issue_relationships_target ON issue_relationships (target_issue_id);

CREATE TABLE issue_custom_filter_fields (
    project_id uuid NOT NULL REFERENCES projects(id),
    legacy_field_id integer NOT NULL CHECK (legacy_field_id > 0),
    kind text NOT NULL CHECK (kind IN ('text','enum','date')),
    read_threshold smallint NOT NULL DEFAULT 25,
    PRIMARY KEY (project_id, legacy_field_id)
);
CREATE TABLE issue_custom_filter_values (
    issue_id uuid NOT NULL REFERENCES issues(id),
    legacy_field_id integer NOT NULL CHECK (legacy_field_id > 0),
    value text,
    choices text[],
    epoch_date bigint,
    CHECK (num_nonnulls(value, choices, epoch_date) <= 1),
    PRIMARY KEY (issue_id, legacy_field_id)
);

CREATE TABLE workspace_filter_policies (
    scope text PRIMARY KEY CHECK (scope = '' OR scope = lower(NULLIF(scope,'')::uuid::text)),
    persistent_threshold smallint NOT NULL DEFAULT 25,
    named_threshold smallint NOT NULL DEFAULT 25,
    summary_threshold smallint NOT NULL DEFAULT 70,
    private_note_threshold smallint NOT NULL DEFAULT 55,
    handler_threshold smallint NOT NULL DEFAULT 25,
    monitor_threshold smallint NOT NULL DEFAULT 25,
    tag_threshold smallint NOT NULL DEFAULT 25
);

CREATE TABLE workspace_working_filters (
    actor_id text NOT NULL,
    scope text NOT NULL CHECK (scope = '' OR scope = lower(NULLIF(scope,'')::uuid::text)),
    filter jsonb NOT NULL,
    PRIMARY KEY (actor_id, scope)
);

CREATE TABLE workspace_named_filters (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id text NOT NULL,
    scope text NOT NULL CHECK (scope = '' OR scope = lower(NULLIF(scope,'')::uuid::text)),
    name text NOT NULL,
    is_public boolean NOT NULL,
    filter jsonb NOT NULL
);
CREATE INDEX workspace_named_filters_scope ON workspace_named_filters (scope, owner_id);
