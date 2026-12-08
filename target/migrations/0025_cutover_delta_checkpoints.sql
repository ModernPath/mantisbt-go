-- Epic 977: extend migration_checkpoints with tamper-verification digests
-- for resumable cutover final-delta application.
ALTER TABLE migration_checkpoints
    ADD COLUMN operation_digest text NOT NULL DEFAULT '',
    ADD COLUMN cursor_digest text NOT NULL DEFAULT '';
