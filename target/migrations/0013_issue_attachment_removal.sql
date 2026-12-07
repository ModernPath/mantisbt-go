-- SR-339 remembers status transitions and preserves source exclusions after removing file bytes.
ALTER TABLE issues ADD COLUMN attachment_status_generation bigint NOT NULL DEFAULT 1 CHECK (attachment_status_generation > 0);
CREATE FUNCTION issue_attachment_advance_status() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    NEW.attachment_status_generation := OLD.attachment_status_generation + 1;
    RETURN NEW;
END;
$$;
CREATE TRIGGER issue_attachment_status_generation BEFORE UPDATE OF status ON issues
FOR EACH ROW WHEN (OLD.status IS DISTINCT FROM NEW.status) EXECUTE FUNCTION issue_attachment_advance_status();

ALTER TABLE issue_attachments ADD COLUMN removal_identity uuid NOT NULL UNIQUE DEFAULT gen_random_uuid();
CREATE FUNCTION issue_attachment_keep_removal_identity() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION 'attachment removal identity cannot change';
END;
$$;
CREATE TRIGGER issue_attachment_keep_removal_identity BEFORE UPDATE OF removal_identity ON issue_attachments
FOR EACH ROW WHEN (OLD.removal_identity IS DISTINCT FROM NEW.removal_identity)
EXECUTE FUNCTION issue_attachment_keep_removal_identity();
ALTER TABLE issue_attachment_upload_policies
    ADD COLUMN remove_threshold smallint NOT NULL DEFAULT 55 CHECK (remove_threshold IN (10,25,40,55,70)),
    ADD COLUMN allow_owner_remove boolean NOT NULL DEFAULT false;

CREATE TABLE issue_attachment_source_aliases (
    source_instance text NOT NULL CHECK (source_instance <> ''),
    source_entity text NOT NULL CHECK (source_entity <> ''),
    source_file_id text NOT NULL CHECK (source_file_id <> ''),
    attachment_id uuid REFERENCES issue_attachments(id) ON UPDATE RESTRICT ON DELETE SET NULL,
    PRIMARY KEY (source_instance, source_entity, source_file_id)
);
CREATE INDEX issue_attachment_source_aliases_attachment ON issue_attachment_source_aliases (attachment_id);
CREATE FUNCTION issue_attachment_keep_source_exclusion() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        IF OLD.attachment_id IS NULL THEN
            RAISE EXCEPTION 'a removed attachment source cannot be discarded';
        END IF;
        RETURN OLD;
    END IF;
    IF OLD.attachment_id IS NULL AND (NEW.attachment_id IS NOT NULL OR
       ROW(NEW.source_instance, NEW.source_entity, NEW.source_file_id) IS DISTINCT FROM
       ROW(OLD.source_instance, OLD.source_entity, OLD.source_file_id)) THEN
        RAISE EXCEPTION 'a removed attachment source cannot be rebound';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER issue_attachment_keep_source_exclusion BEFORE UPDATE OR DELETE ON issue_attachment_source_aliases
FOR EACH ROW EXECUTE FUNCTION issue_attachment_keep_source_exclusion();
