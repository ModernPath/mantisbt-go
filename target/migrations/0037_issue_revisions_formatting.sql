CREATE TABLE project_formatting_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    format_profile text NOT NULL DEFAULT 'plain' CHECK (format_profile IN ('plain', 'markdown')),
    markdown_enabled boolean NOT NULL DEFAULT false,
    autolink_urls boolean NOT NULL DEFAULT true,
    autolink_issues boolean NOT NULL DEFAULT true,
    date_format text NOT NULL DEFAULT 'Y-m-d H:i',
    revision_view_threshold smallint NOT NULL DEFAULT 55 CHECK (revision_view_threshold IN (10,25,40,55,70))
);

CREATE OR REPLACE FUNCTION read_issue_field_revisions(
    p_issue_id uuid, p_field_key text, p_before_version bigint DEFAULT 0, p_limit int DEFAULT 25
) RETURNS TABLE (
    version bigint, body text, actor_id text, occurred_at timestamptz, provenance text
)
LANGUAGE plpgsql STABLE SECURITY DEFINER
AS $$
BEGIN
    RETURN QUERY
    SELECT r.version, r.body, r.actor_id, r.occurred_at, r.provenance
    FROM issue_field_revisions r
    WHERE r.issue_id = p_issue_id
      AND r.field_key = p_field_key
      AND (p_before_version <= 0 OR r.version < p_before_version)
    ORDER BY r.version DESC
    LIMIT least(greatest(coalesce(nullif(p_limit, 0), 25), 1), 25);
END;
$$;

REVOKE ALL ON FUNCTION read_issue_field_revisions(uuid, text, bigint, int) FROM PUBLIC;

CREATE OR REPLACE FUNCTION read_note_revisions(
    p_issue_id uuid, p_note_id uuid, p_before_version bigint DEFAULT 0, p_limit int DEFAULT 25
) RETURNS TABLE (
    version bigint, actor_id text, previous_body text, body text, created_at timestamptz
)
LANGUAGE plpgsql STABLE SECURITY DEFINER
AS $$
BEGIN
    RETURN QUERY
    SELECT r.version, r.actor_id, r.previous_body, r.body, r.created_at
    FROM issue_note_revisions r
    JOIN issue_notes n ON n.issue_id = r.issue_id AND n.id = r.note_id AND n.retired_at IS NULL
    WHERE r.issue_id = p_issue_id
      AND r.note_id = p_note_id
      AND (p_before_version <= 0 OR r.version < p_before_version)
    ORDER BY r.version DESC
    LIMIT least(greatest(coalesce(nullif(p_limit, 0), 25), 1), 25);
END;
$$;

REVOKE ALL ON FUNCTION read_note_revisions(uuid, uuid, bigint, int) FROM PUBLIC;
