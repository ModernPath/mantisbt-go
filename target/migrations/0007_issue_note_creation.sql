ALTER TABLE issue_notes
    ADD COLUMN created_at timestamptz,
    ADD COLUMN version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    ADD CONSTRAINT issue_notes_owner_pair UNIQUE (issue_id, id);

CREATE TABLE issue_note_policies (
    project_id uuid PRIMARY KEY REFERENCES projects(id),
    add_threshold smallint NOT NULL DEFAULT 25 CHECK (add_threshold IN (10,25,40,55,70)),
    private_threshold smallint NOT NULL DEFAULT 25 CHECK (private_threshold IN (10,25,40,55,70)),
    readonly_override smallint NOT NULL DEFAULT 70 CHECK (readonly_override IN (10,25,40,55,70))
);

CREATE TABLE issue_note_activity (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    issue_id uuid NOT NULL,
    note_id uuid NOT NULL,
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamptz NOT NULL,
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id)
);
CREATE INDEX issue_note_activity_issue ON issue_note_activity (issue_id, created_at, id);

CREATE TABLE issue_note_receipts (
    actor_id text NOT NULL,
    issue_id uuid NOT NULL,
    submission_key text NOT NULL,
    fingerprint bytea NOT NULL CHECK (octet_length(fingerprint)=32),
    note_id uuid NOT NULL,
    PRIMARY KEY (actor_id, issue_id, submission_key),
    FOREIGN KEY (issue_id, note_id) REFERENCES issue_notes(issue_id, id)
);
