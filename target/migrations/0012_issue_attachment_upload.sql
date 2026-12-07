-- SR-338 configures file validation and keeps receipts and activity with each upload.
CREATE TABLE issue_attachment_upload_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    enabled boolean NOT NULL DEFAULT true,
    upload_threshold smallint NOT NULL DEFAULT 25 CHECK (upload_threshold IN (10,25,40,55,70)),
    allow_reporter boolean NOT NULL DEFAULT true,
    max_file_bytes bigint NOT NULL DEFAULT 5242880 CHECK (max_file_bytes > 0),
    max_files integer NOT NULL DEFAULT 10 CHECK (max_files > 0),
    allowed_extensions text[] NOT NULL DEFAULT '{}',
    denied_extensions text[] NOT NULL DEFAULT '{svg}',
    media_types jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(media_types) = 'object')
);

CREATE TABLE issue_attachment_upload_receipts (
    actor_id text NOT NULL,
    submission_key text NOT NULL,
    issue_id uuid NOT NULL REFERENCES issues(id),
    note_id uuid,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint) = 32),
    result jsonb NOT NULL,
    PRIMARY KEY (actor_id, submission_key),
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id)
);

CREATE TABLE issue_attachment_activity (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_id uuid NOT NULL REFERENCES issues(id),
    note_id uuid,
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id)
);
CREATE INDEX issue_attachment_activity_owner ON issue_attachment_activity(issue_id, note_id);

-- SR-338 policy writes use the exclusive side of the same transaction key as uploads.
CREATE FUNCTION issue_attachment_authorization_key(application_schema text, kind text, target text) RETURNS bigint
LANGUAGE sql STABLE STRICT SET search_path = pg_catalog AS $$
    SELECT hashtextextended('mantis.attachment-authorization.' || current_database() || ':' || application_schema || ':' || kind || ':' || target, 0)
$$;

CREATE FUNCTION issue_attachment_guard_policy_write() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    before_key text;
    after_key text;
    guard_target text;
BEGIN
    IF TG_OP <> 'INSERT' THEN
        before_key := to_jsonb(OLD)->>TG_ARGV[1];
    END IF;
    IF TG_OP <> 'DELETE' THEN
        after_key := to_jsonb(NEW)->>TG_ARGV[1];
    END IF;
    FOR guard_target IN SELECT DISTINCT k FROM unnest(ARRAY[before_key, after_key]) AS k WHERE k IS NOT NULL ORDER BY k LOOP
        PERFORM pg_advisory_xact_lock(issue_attachment_authorization_key(TG_TABLE_SCHEMA, TG_ARGV[0], guard_target));
    END LOOP;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER issue_attachments_guard_actor_role BEFORE INSERT OR UPDATE OR DELETE ON project_actor_roles
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('actor', 'actor_id');
CREATE TRIGGER issue_attachments_guard_membership BEFORE INSERT OR UPDATE OR DELETE ON project_members
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
CREATE TRIGGER issue_attachments_guard_project BEFORE INSERT OR UPDATE OR DELETE ON projects
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'id');
CREATE TRIGGER issue_attachments_guard_category BEFORE INSERT OR UPDATE OR DELETE ON project_categories
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
CREATE TRIGGER issue_attachments_guard_issue_policy BEFORE INSERT OR UPDATE OR DELETE ON project_issue_read_policies
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
CREATE TRIGGER issue_attachments_guard_note_policy BEFORE INSERT OR UPDATE OR DELETE ON issue_note_policies
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
CREATE TRIGGER issue_attachments_guard_note_read_policy BEFORE INSERT OR UPDATE OR DELETE ON workspace_filter_policies
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'scope');
CREATE TRIGGER issue_attachments_guard_upload_policy BEFORE INSERT OR UPDATE OR DELETE ON issue_attachment_upload_policies
FOR EACH ROW EXECUTE FUNCTION issue_attachment_guard_policy_write('project', 'project_id');
