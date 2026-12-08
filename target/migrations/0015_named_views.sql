CREATE UNIQUE INDEX workspace_named_filters_owner_scope_name
    ON workspace_named_filters (owner_id, scope, name);
