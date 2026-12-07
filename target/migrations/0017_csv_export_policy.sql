ALTER TABLE workspace_filter_policies
    ADD COLUMN export_threshold smallint NOT NULL DEFAULT 25;
