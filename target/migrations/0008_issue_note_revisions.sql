ALTER TABLE issue_note_policies
    ADD COLUMN owner_edit_threshold smallint NOT NULL DEFAULT 55 CHECK (owner_edit_threshold IN (10,25,40,55,70)),
    ADD COLUMN other_edit_threshold smallint NOT NULL DEFAULT 55 CHECK (other_edit_threshold IN (10,25,40,55,70));

ALTER TABLE issue_notes ADD COLUMN edited_at timestamptz;

CREATE TABLE issue_note_revisions (
    issue_id uuid NOT NULL,
    note_id uuid NOT NULL,
    version bigint NOT NULL CHECK (version > 1),
    actor_id text NOT NULL,
    previous_body text NOT NULL,
    body text NOT NULL CHECK (body <> previous_body),
    created_at timestamptz NOT NULL,
    PRIMARY KEY (note_id, version),
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id)
);
