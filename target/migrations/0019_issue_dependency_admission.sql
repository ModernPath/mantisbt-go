-- Epic 943. The semantic projection omits opaque imported relationship types.
-- Expose only whether such a type prevents verification for this parent.
CREATE FUNCTION issue_dependency_has_unknown_relationship(parent_id uuid) RETURNS boolean
LANGUAGE sql STABLE STRICT SECURITY DEFINER AS $$
    SELECT EXISTS (
        SELECT 1 FROM issue_relationship_import_rows raw
        JOIN issue_relationship_quarantine held
            ON held.source_issue_id=raw.pair_source_id AND held.target_issue_id=raw.pair_target_id
        WHERE (raw.pair_source_id=parent_id OR raw.pair_target_id=parent_id)
            AND raw.relationship_type NOT BETWEEN 0 AND 4
    )
$$;

DO $$
BEGIN
    EXECUTE format('ALTER FUNCTION issue_dependency_has_unknown_relationship(uuid) SET search_path TO pg_catalog, %I, pg_temp', current_schema());
END;
$$;
REVOKE ALL ON FUNCTION issue_dependency_has_unknown_relationship(uuid) FROM PUBLIC;
