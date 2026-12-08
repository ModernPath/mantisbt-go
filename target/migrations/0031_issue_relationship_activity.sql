-- Epic 944: keep the sibling on attributed activity so a later permission
-- withdrawal can suppress the corresponding event in both issue readers.
CREATE TABLE issue_relationship_activity (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_id uuid NOT NULL REFERENCES issues(id),
    sibling_id uuid NOT NULL REFERENCES issues(id),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    event_type text NOT NULL CHECK (event_type IN ('relationship_added','relationship_changed','relationship_removed')),
    prior_kind integer CHECK (prior_kind BETWEEN 0 AND 4),
    next_kind integer CHECK (next_kind BETWEEN 0 AND 4),
    created_at timestamptz NOT NULL,
    CHECK (issue_id <> sibling_id),
    CHECK ((event_type = 'relationship_added') = (prior_kind IS NULL)),
    CHECK ((event_type = 'relationship_removed') = (next_kind IS NULL)),
    CHECK (prior_kind IS DISTINCT FROM next_kind)
);
CREATE INDEX issue_relationship_activity_owner ON issue_relationship_activity(issue_id, created_at, id);
