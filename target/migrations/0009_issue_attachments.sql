-- SR-337: preserve the owning issue when an attachment also belongs to a note.
CREATE TABLE issue_attachments (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issue_id uuid NOT NULL REFERENCES issues(id) ON UPDATE RESTRICT ON DELETE RESTRICT,
    note_id uuid,
    uploader_id text NOT NULL,
    filename text NOT NULL,
    media_type text NOT NULL,
    byte_count integer NOT NULL CHECK (byte_count = octet_length(bytes)),
    bytes bytea NOT NULL,
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id) ON UPDATE RESTRICT ON DELETE RESTRICT
);

CREATE INDEX issue_attachments_owner ON issue_attachments(issue_id, note_id);
