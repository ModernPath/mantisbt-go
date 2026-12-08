CREATE TABLE issue_duplicate_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues (id),
    original_issue_id uuid NOT NULL REFERENCES issues (id),
    project_id uuid NOT NULL REFERENCES projects (id),
    original_project_id uuid NOT NULL REFERENCES projects (id),
    relationship_id uuid NOT NULL,
    actor_id text NOT NULL CHECK (actor_id <> ''),
    occurred_at timestamptz NOT NULL,
    change_id uuid NOT NULL UNIQUE,
    CHECK (issue_id <> original_issue_id),
    FOREIGN KEY (issue_id, change_id) REFERENCES issue_changes (issue_id, id)
);

-- A relationship can later be removed. Its identifier remains in the private event.
CREATE FUNCTION append_issue_duplicate_event(source_id uuid, original_id uuid, edge_id uuid, revision_number bigint)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
AS $$
DECLARE
    appended uuid;
BEGIN
    INSERT INTO issue_duplicate_events (
        issue_id, original_issue_id, project_id, original_project_id,
        relationship_id, actor_id, occurred_at, change_id
    )
    SELECT source.id, original.id, source.project_id, original.project_id,
        edge.id, change.actor_id, change.occurred_at, change.id
    FROM issues source
    JOIN issue_changes change ON change.issue_id=source.id AND change.revision=source.write_revision
        AND change.occurred_at=source.updated_at
    JOIN issues original ON original.id=original_id
    JOIN issue_relationships edge ON edge.id=edge_id AND (
        (edge.source_issue_id=source.id AND edge.target_issue_id=original.id AND edge.relationship_type=0)
        OR (edge.target_issue_id=source.id AND edge.source_issue_id=original.id AND edge.relationship_type=4)
    )
    WHERE source.id=source_id AND source.write_revision=revision_number AND source.resolution='duplicate'
        AND EXISTS (
            SELECT 1 FROM issue_history activity
            WHERE activity.issue_id=source.id AND activity.actor_id=change.actor_id
                AND activity.created_at=change.occurred_at AND activity.event_type='issue_duplicate_resolved'
        )
    RETURNING id INTO STRICT appended;
END;
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION append_issue_duplicate_event(uuid,uuid,uuid,bigint) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;
REVOKE ALL ON FUNCTION append_issue_duplicate_event(uuid,uuid,uuid,bigint) FROM PUBLIC;
