-- Epic 944 L3: preserve the imported graph while making each unambiguous pair writable.
CREATE FUNCTION issue_relationship_complement(kind integer) RETURNS integer
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT CASE kind WHEN 0 THEN 4 WHEN 4 THEN 0 WHEN 2 THEN 3 WHEN 3 THEN 2 ELSE kind END
$$;

CREATE TABLE issue_relationship_import_rows (
    source_issue_id uuid NOT NULL,
    target_issue_id uuid NOT NULL,
    relationship_type integer NOT NULL,
    pair_source_id uuid GENERATED ALWAYS AS (least(source_issue_id,target_issue_id)) STORED,
    pair_target_id uuid GENERATED ALWAYS AS (greatest(source_issue_id,target_issue_id)) STORED,
    PRIMARY KEY (source_issue_id,target_issue_id,relationship_type)
);
CREATE INDEX issue_relationship_import_pair ON issue_relationship_import_rows (pair_source_id,pair_target_id);

CREATE TABLE issue_relationship_quarantine (
    source_issue_id uuid NOT NULL,
    target_issue_id uuid NOT NULL,
    PRIMARY KEY (source_issue_id,target_issue_id),
    CHECK (source_issue_id < target_issue_id)
);

-- Keep exact provenance for equivalent encodings as well as conflicts. Archived
-- endpoints have no foreign key so historical input survives endpoint removal.
ALTER TABLE issue_relationships
    ADD COLUMN id uuid NOT NULL DEFAULT gen_random_uuid(),
    ADD COLUMN version bigint NOT NULL DEFAULT 1;
INSERT INTO issue_relationship_import_rows (source_issue_id,target_issue_id,relationship_type)
    SELECT source_issue_id,target_issue_id,relationship_type FROM issue_relationships;
INSERT INTO issue_relationship_quarantine (source_issue_id,target_issue_id)
    SELECT pair_source_id,pair_target_id FROM issue_relationship_import_rows
    GROUP BY pair_source_id,pair_target_id
    HAVING bool_or(relationship_type NOT BETWEEN 0 AND 4)
        OR count(DISTINCT CASE WHEN source_issue_id=pair_source_id THEN relationship_type
            ELSE issue_relationship_complement(relationship_type) END)>1;

DELETE FROM issue_relationships;
INSERT INTO issue_relationships (source_issue_id,target_issue_id,relationship_type)
    SELECT DISTINCT raw.pair_source_id,raw.pair_target_id,
        CASE WHEN raw.source_issue_id=raw.pair_source_id THEN raw.relationship_type
            ELSE issue_relationship_complement(raw.relationship_type) END
    FROM issue_relationship_import_rows raw
    WHERE NOT EXISTS (
        SELECT 1 FROM issue_relationship_quarantine held
        WHERE held.source_issue_id=raw.pair_source_id AND held.target_issue_id=raw.pair_target_id
    );
ALTER TABLE issue_relationships
    ADD CONSTRAINT issue_relationship_canonical_pair CHECK (source_issue_id < target_issue_id),
    ADD CONSTRAINT issue_relationship_supported_type CHECK (relationship_type BETWEEN 0 AND 4),
    ADD CONSTRAINT issue_relationship_valid_version CHECK (version > 0),
    ADD CONSTRAINT issue_relationship_unique_pair UNIQUE (source_issue_id,target_issue_id),
    ADD CONSTRAINT issue_relationship_unique_identity UNIQUE (id);

-- The workspace and Reporting authorize both endpoints from the same snapshot.
-- IDs and versions exist only for active rows and are needed by mutation controls.
CREATE VIEW issue_relationship_projection WITH (security_barrier=true) AS
    SELECT active.source_issue_id,active.target_issue_id,active.relationship_type,
        CASE WHEN held.source_issue_id IS NULL THEN active.id END AS id,
        CASE WHEN held.source_issue_id IS NULL THEN active.version END AS version
    FROM issue_relationships active
    LEFT JOIN issue_relationship_quarantine held
        ON held.source_issue_id=active.source_issue_id AND held.target_issue_id=active.target_issue_id
    UNION
    SELECT raw.pair_source_id,raw.pair_target_id,
        CASE WHEN raw.source_issue_id=raw.pair_source_id THEN raw.relationship_type
            ELSE issue_relationship_complement(raw.relationship_type) END,
        NULL::uuid,NULL::bigint
    FROM issue_relationship_import_rows raw
    JOIN issue_relationship_quarantine held
        ON held.source_issue_id=raw.pair_source_id AND held.target_issue_id=raw.pair_target_id
    JOIN issues source_endpoint ON source_endpoint.id=raw.pair_source_id
    JOIN issues target_endpoint ON target_endpoint.id=raw.pair_target_id
    WHERE raw.relationship_type BETWEEN 0 AND 4;

REVOKE ALL ON issue_relationship_import_rows,issue_relationship_quarantine,issue_relationship_projection FROM PUBLIC;

-- Writers acquire this lock after the endpoint guards and before reading
-- quarantine or active state. The key must use the application's schema.
CREATE FUNCTION issue_relationship_pair_lock_key(first_issue uuid, second_issue uuid) RETURNS bigint
LANGUAGE sql STABLE STRICT AS $$
    SELECT pg_catalog.hashtextextended('mantis.issue.relationship-pair:' || pg_catalog.current_database() || ':'
        || pg_catalog.current_schema() || ':' || least(first_issue,second_issue) || ':' || greatest(first_issue,second_issue), 0)
$$;

CREATE FUNCTION issue_relationship_pair_quarantined(first_issue uuid, second_issue uuid) RETURNS boolean
LANGUAGE sql STABLE STRICT SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT 1 FROM issue_relationship_quarantine held
        WHERE held.source_issue_id=least(first_issue,second_issue) AND held.target_issue_id=greatest(first_issue,second_issue)
    )
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION issue_relationship_pair_quarantined(uuid,uuid) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;
REVOKE ALL ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) FROM PUBLIC;

-- This constraint-like check is a second line of defense. Command callers
-- still own lock ordering and semantic-parent discovery before mutating a row.
CREATE FUNCTION issue_relationship_guard_write() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    prior_source uuid;
BEGIN
    IF TG_OP='DELETE' THEN
        IF issue_relationship_pair_quarantined(OLD.source_issue_id,OLD.target_issue_id) THEN
            RAISE EXCEPTION 'relationship pair unavailable for mutation' USING ERRCODE='23514';
        END IF;
        RETURN OLD;
    END IF;
    IF NEW.source_issue_id>NEW.target_issue_id THEN
        prior_source := NEW.source_issue_id;
        NEW.source_issue_id := NEW.target_issue_id;
        NEW.target_issue_id := prior_source;
        NEW.relationship_type := issue_relationship_complement(NEW.relationship_type);
    END IF;
    IF issue_relationship_pair_quarantined(NEW.source_issue_id,NEW.target_issue_id) THEN
        RAISE EXCEPTION 'relationship pair unavailable for mutation' USING ERRCODE='23514';
    END IF;
    IF TG_OP='UPDATE' AND (
        NEW.id IS DISTINCT FROM OLD.id OR NEW.source_issue_id IS DISTINCT FROM OLD.source_issue_id
        OR NEW.target_issue_id IS DISTINCT FROM OLD.target_issue_id
        OR NEW.version IS DISTINCT FROM CASE WHEN NEW.relationship_type=OLD.relationship_type
            THEN OLD.version ELSE OLD.version+1 END
    ) THEN
        RAISE EXCEPTION 'invalid relationship identity or version change' USING ERRCODE='23514';
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER issue_relationship_guard_before_write
    BEFORE INSERT OR UPDATE OR DELETE ON issue_relationships
    FOR EACH ROW EXECUTE FUNCTION issue_relationship_guard_write();
