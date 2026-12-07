CREATE TABLE projects (
    id uuid PRIMARY KEY,
    name text NOT NULL,
    enabled boolean NOT NULL,
    is_public boolean NOT NULL
);

CREATE TABLE project_members (
    project_id uuid NOT NULL REFERENCES projects(id),
    actor_id text NOT NULL,
    PRIMARY KEY (project_id, actor_id)
);
