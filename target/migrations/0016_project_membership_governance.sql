CREATE TABLE site_roles (
    actor_id text PRIMARY KEY,
    site_role text NOT NULL CHECK (site_role IN ('site_manager', 'site_administrator'))
);
