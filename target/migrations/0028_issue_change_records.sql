-- Epic 942 W3 and W5. This counter is independent of the product version.
ALTER TABLE issues ADD COLUMN write_revision bigint NOT NULL DEFAULT 1 CHECK (write_revision > 0);

CREATE TABLE issue_changes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues (id),
    revision bigint NOT NULL CHECK (revision > 1),
    actor_id text NOT NULL CHECK (actor_id <> ''),
    occurred_at timestamptz NOT NULL,
    UNIQUE (issue_id, revision),
    UNIQUE (issue_id, id)
);

CREATE TABLE issue_change_fields (
    change_id uuid NOT NULL REFERENCES issue_changes (id),
    field_key text NOT NULL CHECK (field_key IN ('summary','priority','assignee','status','resolution')),
    previous_value jsonb NOT NULL,
    edited_value jsonb NOT NULL,
    PRIMARY KEY (change_id, field_key),
    CHECK (previous_value <> edited_value)
);

CREATE TABLE issue_field_revisions (
    issue_id uuid NOT NULL REFERENCES issues (id),
    field_key text NOT NULL CHECK (field_key IN ('description','steps_to_reproduce','additional_information')),
    version bigint NOT NULL CHECK (version > 0),
    change_id uuid NOT NULL,
    body text NOT NULL,
    actor_id text,
    occurred_at timestamptz,
    provenance text NOT NULL CHECK (provenance IN ('original','earliest_available','edit')),
    PRIMARY KEY (issue_id, field_key, version),
    FOREIGN KEY (issue_id, change_id) REFERENCES issue_changes (issue_id, id),
    CHECK ((provenance = 'edit') = (version > 1)),
    CHECK (provenance = 'earliest_available' OR (actor_id IS NOT NULL AND occurred_at IS NOT NULL))
);

-- The runtime can append through this operation after it locks and updates the issue.
-- It has no direct access to either historical values table.
CREATE FUNCTION append_issue_change(
    changed_issue uuid, changed_revision bigint, acting_user text, change_time timestamptz,
    fields jsonb, text_fields jsonb
) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER
AS $$
DECLARE
    new_change uuid;
    revision_number bigint;
    item record;
    original_actor text;
    original_time timestamptz;
    origin_kind text;
BEGIN
    INSERT INTO issue_changes (issue_id, revision, actor_id, occurred_at)
    SELECT id, write_revision, acting_user, change_time FROM issues
    WHERE id=changed_issue AND write_revision=changed_revision AND updated_at=change_time
    RETURNING id INTO STRICT new_change;

    INSERT INTO issue_change_fields (change_id, field_key, previous_value, edited_value)
    SELECT new_change, entry.key, entry.value->'previous', entry.value->'edited'
    FROM jsonb_each(fields) AS entry;

    SELECT reporter_id, created_at INTO original_actor, original_time FROM issues
    WHERE id=changed_issue AND legacy_issue_id IS NULL AND EXISTS (
        SELECT 1 FROM issue_submission_receipts receipt WHERE receipt.issue_id=changed_issue
    );
    origin_kind := CASE WHEN original_actor IS NULL THEN 'earliest_available' ELSE 'original' END;

    FOR item IN SELECT key, value FROM jsonb_each(text_fields) LOOP
        SELECT COALESCE(max(version), 0) INTO revision_number FROM issue_field_revisions
        WHERE issue_id=changed_issue AND field_key=item.key;
        IF revision_number = 0 THEN
            INSERT INTO issue_field_revisions
                (issue_id, field_key, version, change_id, body, actor_id, occurred_at, provenance)
            VALUES (changed_issue, item.key, 1, new_change, item.value->>'previous', original_actor, original_time, origin_kind);
            revision_number := 1;
        END IF;
        INSERT INTO issue_field_revisions
            (issue_id, field_key, version, change_id, body, actor_id, occurred_at, provenance)
        VALUES (changed_issue, item.key, revision_number+1, new_change, item.value->>'edited', acting_user, change_time, 'edit');
    END LOOP;
END;
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;
REVOKE ALL ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) FROM PUBLIC;
