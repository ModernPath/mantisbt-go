-- Epic 974: the Migration context's run, checkpoint, key-map and exception
-- records for `mantis import load`. SR-379 c:8f011ba0, SR-380 c:d7d35daa.
CREATE TABLE migration_runs (
    run_id uuid PRIMARY KEY,
    source_instance text NOT NULL CHECK (btrim(source_instance) <> ''),
    transform_version integer NOT NULL CHECK (transform_version > 0),
    manifest_sha256 text NOT NULL CHECK (manifest_sha256 ~ '^[0-9a-f]{64}$'),
    status text NOT NULL CHECK (status IN ('running', 'completed', 'failed')),
    started_at timestamptz NOT NULL,
    finished_at timestamptz
);
CREATE INDEX migration_runs_source ON migration_runs (source_instance, started_at);

CREATE TABLE migration_checkpoints (
    run_id uuid NOT NULL REFERENCES migration_runs (run_id),
    sequence integer NOT NULL CHECK (sequence > 0),
    entity_group text NOT NULL,
    last_source_key text NOT NULL,
    committed_at timestamptz NOT NULL,
    PRIMARY KEY (run_id, sequence)
);

CREATE TABLE migration_key_map (
    source_instance text NOT NULL CHECK (btrim(source_instance) <> ''),
    entity_group text NOT NULL CHECK (entity_group <> ''),
    source_key text NOT NULL CHECK (source_key <> ''),
    target_id text NOT NULL CHECK (target_id <> ''),
    payload_sha256 text NOT NULL CHECK (payload_sha256 ~ '^[0-9a-f]{64}$'),
    run_id uuid NOT NULL REFERENCES migration_runs (run_id),
    PRIMARY KEY (source_instance, entity_group, source_key),
    CONSTRAINT migration_key_map_target UNIQUE (entity_group, target_id)
);

CREATE TABLE migration_exceptions (
    run_id uuid NOT NULL REFERENCES migration_runs (run_id),
    source_instance text NOT NULL CHECK (btrim(source_instance) <> ''),
    entity_group text NOT NULL CHECK (entity_group <> ''),
    source_key text NOT NULL CHECK (source_key <> ''),
    reason text NOT NULL CHECK (reason <> ''),
    detail text NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL,
    PRIMARY KEY (source_instance, entity_group, source_key, reason)
);
