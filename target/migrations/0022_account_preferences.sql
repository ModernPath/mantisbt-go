CREATE TABLE actor_preferences (
    actor_id TEXT PRIMARY KEY,
    timezone TEXT NOT NULL,
    language TEXT NOT NULL,
    redirect_delay INTEGER NOT NULL CHECK (redirect_delay >= 0 AND redirect_delay <= 30),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
