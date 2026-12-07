CREATE TABLE account_recovery_profiles (
    actor_id TEXT PRIMARY KEY,
    email TEXT NOT NULL,
    pending_email TEXT NULL,
    password_verifier TEXT NULL,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX account_recovery_profiles_email_lower_idx
    ON account_recovery_profiles (LOWER(email));

CREATE TABLE account_recovery_tokens (
    token_hash BYTEA PRIMARY KEY,
    actor_id TEXT NOT NULL REFERENCES account_recovery_profiles(actor_id) ON DELETE CASCADE,
    purpose TEXT NOT NULL CHECK (purpose IN ('password_recovery', 'email_change')),
    target_email TEXT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX account_recovery_tokens_actor_idx
    ON account_recovery_tokens (actor_id, expires_at DESC);
