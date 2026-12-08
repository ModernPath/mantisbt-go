-- Epic 944. Preserve the typed project and metadata mappings and private move fact.
ALTER TABLE issue_change_fields DROP CONSTRAINT issue_change_fields_field_key_check;
ALTER TABLE issue_change_fields ADD CONSTRAINT issue_change_fields_field_key_check CHECK (field_key IN (
    'summary','priority','assignee','status','resolution',
    'project','category','legacy_status','legacy_resolution','version','fixed_in_version','target_version','custom_fields'
));

CREATE TABLE issue_move_events (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues (id),
    source_project_id uuid NOT NULL REFERENCES projects (id),
    destination_project_id uuid NOT NULL REFERENCES projects (id),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    occurred_at timestamptz NOT NULL,
    change_id uuid NOT NULL UNIQUE,
    note_id uuid,
    CHECK (source_project_id <> destination_project_id),
    FOREIGN KEY (issue_id, change_id) REFERENCES issue_changes (issue_id, id),
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes (issue_id, id)
);

CREATE FUNCTION append_issue_move_event(changed_issue uuid, changed_revision bigint, source_project uuid, move_note uuid)
RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
AS $$
DECLARE
    appended uuid;
BEGIN
    INSERT INTO issue_move_events (issue_id, source_project_id, destination_project_id, actor_id, occurred_at, change_id, note_id)
    SELECT change.issue_id, source_project, parent.project_id, change.actor_id, change.occurred_at, change.id, move_note
    FROM issue_changes change
    JOIN issues parent ON parent.id=change.issue_id AND parent.write_revision=change.revision
        AND parent.updated_at=change.occurred_at
    JOIN issue_change_fields scope ON scope.change_id=change.id AND scope.field_key='project'
        AND scope.previous_value=to_jsonb(source_project) AND scope.edited_value=to_jsonb(parent.project_id)
    WHERE change.issue_id=changed_issue AND change.revision=changed_revision
        AND EXISTS (
            SELECT 1 FROM issue_history activity
            WHERE activity.issue_id=change.issue_id AND activity.actor_id=change.actor_id
                AND activity.created_at=change.occurred_at AND activity.event_type='issue_moved'
        )
        AND (move_note IS NULL OR EXISTS (
            SELECT 1 FROM issue_notes note
            JOIN issue_note_activity activity ON activity.issue_id=note.issue_id AND activity.note_id=note.id
            WHERE note.id=move_note AND note.issue_id=changed_issue AND note.author_id=change.actor_id
                AND note.created_at=change.occurred_at AND activity.actor_id=change.actor_id
                AND activity.created_at=change.occurred_at AND activity.event_type='note_added'
        ))
    RETURNING id INTO STRICT appended;
END;
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION append_issue_move_event(uuid,bigint,uuid,uuid) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;

REVOKE ALL ON issue_move_events FROM PUBLIC;
REVOKE ALL ON FUNCTION append_issue_move_event(uuid,bigint,uuid,uuid) FROM PUBLIC;
