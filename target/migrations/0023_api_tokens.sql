-- SR-351-0 personal API tokens: only the SHA-256 digest of a token value is stored.
CREATE TABLE api_tokens (
    id uuid PRIMARY KEY,
    owner_id text NOT NULL CHECK (owner_id <> ''),
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 128),
    digest bytea NOT NULL UNIQUE CHECK (octet_length(digest) = 32),
    project_ids uuid[] NOT NULL CHECK (cardinality(project_ids) > 0),
    operations text[] NOT NULL CHECK (
        cardinality(operations) > 0 AND operations <@ ARRAY['issue-read', 'issue-report']::text[]
    ),
    expires_at timestamptz,
    created_at timestamptz NOT NULL,
    last_used_at timestamptz,
    CHECK (expires_at IS NULL OR expires_at > created_at),
    CONSTRAINT api_tokens_owner_name UNIQUE (owner_id, name)
);
