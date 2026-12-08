ALTER TABLE projects
    ADD COLUMN status text NOT NULL DEFAULT 'development'
        CHECK (status IN ('development', 'release', 'stable', 'obsolete'));
