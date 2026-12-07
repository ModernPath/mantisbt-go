ALTER TABLE issue_note_policies
    ADD COLUMN owner_delete_threshold smallint NOT NULL DEFAULT 55 CHECK (owner_delete_threshold IN (10,25,40,55,70)),
    ADD COLUMN other_delete_threshold smallint NOT NULL DEFAULT 55 CHECK (other_delete_threshold IN (10,25,40,55,70));

ALTER TABLE issue_notes
    ADD COLUMN retired_at timestamptz,
    ADD COLUMN source_instance text,
    ADD COLUMN source_note_id bigint,
    ADD CONSTRAINT issue_note_source_pair CHECK (
        (source_instance IS NULL AND source_note_id IS NULL) OR
        (source_instance IS NOT NULL AND source_note_id IS NOT NULL AND
         btrim(source_instance) <> '' AND source_note_id > 0)
    ),
    ADD CONSTRAINT issue_note_retired_body CHECK (retired_at IS NULL OR note = '');

CREATE UNIQUE INDEX issue_note_source_identity ON issue_notes (source_instance, source_note_id)
    WHERE source_instance IS NOT NULL;
CREATE UNIQUE INDEX issue_note_single_retirement ON issue_note_activity (note_id)
    WHERE event_type = 'note_deleted';

CREATE FUNCTION prevent_retired_issue_note_changes() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'retired note identity is reserved' USING ERRCODE = '23514';
END;
$$;

CREATE TRIGGER issue_note_retirement_immutable
    BEFORE UPDATE ON issue_notes FOR EACH ROW
    WHEN (OLD.retired_at IS NOT NULL)
    EXECUTE FUNCTION prevent_retired_issue_note_changes();
