-- Epic 973: the lease and run records of `mantis jobs run-due` and
-- `mantis jobs list`. SR-386 (one runner at a time), SR-387 c:e014915c.
-- One lease row per job holds its latest attempt; it is taken with one
-- INSERT ... ON CONFLICT (job) DO UPDATE ... WHERE <due> statement.
CREATE TABLE scheduled_job_leases (
    job text PRIMARY KEY CHECK (btrim(job) <> ''),
    attempt integer NOT NULL CHECK (attempt > 0),
    runner text NOT NULL CHECK (btrim(runner) <> ''),
    started_at timestamptz NOT NULL,
    lease_until timestamptz NOT NULL CHECK (lease_until > started_at),
    finished_at timestamptz,
    outcome text CHECK (outcome IN ('ok', 'failed')),
    category text CHECK (category IN ('error', 'panic', 'timeout', 'interrupted')),
    CHECK ((finished_at IS NULL) = (outcome IS NULL)),
    CHECK ((outcome = 'failed') = (category IS NOT NULL))
);

-- One row per attempt: its job, attempt number, runner, start, lease end,
-- finish and outcome. A running attempt whose lease was taken over is
-- recorded as abandoned.
CREATE TABLE scheduled_job_runs (
    job text NOT NULL CHECK (btrim(job) <> ''),
    attempt integer NOT NULL CHECK (attempt > 0),
    runner text NOT NULL CHECK (btrim(runner) <> ''),
    started_at timestamptz NOT NULL,
    lease_until timestamptz NOT NULL,
    finished_at timestamptz,
    outcome text NOT NULL CHECK (outcome IN ('running', 'ok', 'failed', 'abandoned')),
    category text CHECK (category IN ('error', 'panic', 'timeout', 'interrupted')),
    message text NOT NULL DEFAULT '',
    PRIMARY KEY (job, attempt),
    CHECK ((outcome = 'running') = (finished_at IS NULL)),
    CHECK ((outcome = 'failed') = (category IS NOT NULL))
);
