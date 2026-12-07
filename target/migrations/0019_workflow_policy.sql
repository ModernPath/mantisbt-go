CREATE TABLE workflow_policies (
    scope text PRIMARY KEY CHECK (scope = '' OR scope = lower(NULLIF(scope,'')::uuid::text)),
    transitions jsonb NOT NULL,
    update_threshold smallint NOT NULL DEFAULT 40 CHECK (update_threshold IN (10,25,40,55,70)),
    resolve_threshold smallint NOT NULL DEFAULT 55 CHECK (resolve_threshold IN (10,25,40,55,70)),
    close_threshold smallint NOT NULL DEFAULT 70 CHECK (close_threshold IN (10,25,40,55,70))
);
