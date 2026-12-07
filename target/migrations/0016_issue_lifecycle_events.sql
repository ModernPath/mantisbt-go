-- Epic 943. Private committed lifecycle facts are separate from ordinary activity.
CREATE TABLE issue_lifecycle_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues (id),
    project_id uuid NOT NULL REFERENCES projects (id),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    occurred_at timestamptz NOT NULL,
    change_id uuid NOT NULL UNIQUE,
    event_kind text NOT NULL CHECK (event_kind IN ('issue_status_changed','issue_resolved','issue_closed','issue_reopened')),
    FOREIGN KEY (issue_id, change_id) REFERENCES issue_changes (issue_id, id)
);

CREATE FUNCTION append_issue_lifecycle_event(changed_issue uuid, changed_revision bigint, kind text)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
AS $$
DECLARE
    appended uuid;
BEGIN
    INSERT INTO issue_lifecycle_events (issue_id, project_id, actor_id, occurred_at, change_id, event_kind)
    SELECT change.issue_id, parent.project_id, change.actor_id, change.occurred_at, change.id, kind
    FROM issue_changes change
    JOIN issues parent ON parent.id=change.issue_id AND parent.write_revision=change.revision
        AND parent.updated_at=change.occurred_at
    WHERE change.issue_id=changed_issue AND change.revision=changed_revision
        AND EXISTS (
            SELECT 1 FROM issue_history activity
            WHERE activity.issue_id=change.issue_id AND activity.actor_id=change.actor_id
                AND activity.created_at=change.occurred_at AND activity.event_type=kind
        )
        AND EXISTS (SELECT 1 FROM issue_change_fields field WHERE field.change_id=change.id AND field.field_key='status')
    RETURNING id INTO STRICT appended;
END;
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION append_issue_lifecycle_event(uuid,bigint,text) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;

REVOKE ALL ON issue_lifecycle_events FROM PUBLIC;
REVOKE ALL ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) FROM PUBLIC;
