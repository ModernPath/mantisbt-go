-- Epic 945 S4: note visibility policy is separate from edit permission.
ALTER TABLE issue_note_policies
    ADD COLUMN owner_visibility_threshold smallint NOT NULL DEFAULT 40 CHECK (owner_visibility_threshold IN (10,25,40,55,70)),
    ADD COLUMN visibility_threshold smallint NOT NULL DEFAULT 40 CHECK (visibility_threshold IN (10,25,40,55,70));
