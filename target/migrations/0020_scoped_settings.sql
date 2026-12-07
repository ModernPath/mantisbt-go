CREATE TABLE scoped_reporting_settings (
    scope text PRIMARY KEY CHECK (scope = '' OR scope = lower(NULLIF(scope,'')::uuid::text)),
    page_size integer NOT NULL CHECK (page_size BETWEEN 1 AND 200)
);
