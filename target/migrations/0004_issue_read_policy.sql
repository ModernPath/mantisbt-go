ALTER TABLE project_members ADD COLUMN role_level smallint;

CREATE TABLE project_actor_roles (
    actor_id text PRIMARY KEY,
    role_level smallint NOT NULL
);

CREATE TABLE project_issue_read_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    read_threshold smallint,
    private_threshold smallint,
    limited_threshold smallint,
    limited_mode text
);

CREATE TABLE issue_monitors (
    issue_id uuid NOT NULL REFERENCES issues(id),
    actor_id text NOT NULL,
    PRIMARY KEY (issue_id, actor_id)
);
