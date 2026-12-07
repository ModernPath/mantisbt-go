package operations

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// These are the relations used by the normal reporting and workspace routes in
// the packaged migration set. The migration ledger is checked separately.
var requiredStores = []string{
	"issues", "issue_history", "issue_submission_receipts",
	"projects", "project_members", "project_categories",
	"project_actor_roles", "project_issue_read_policies", "issue_monitors",
	"reporting_queue_settings", "legacy_actor_aliases", "issue_notes", "issue_tags",
	"issue_note_policies", "issue_note_activity", "issue_note_receipts", "issue_attachments",
	"issue_attachment_upload_policies", "issue_attachment_upload_receipts", "issue_attachment_activity",
	"issue_tag_links", "issue_relationships", "issue_custom_filter_fields", "issue_custom_filter_values",
	"workspace_filter_policies", "workspace_working_filters", "workspace_named_filters",
	"api_tokens", // SR-351-0 c:13d5366f
}

// CheckRuntime verifies the schema, migration ledger and runtime privileges
// using the caller's read-only, repeatable-read transaction.
func CheckRuntime(ctx context.Context, tx pgx.Tx, expected string) error {
	if err := CheckSchema(ctx, tx, expected); err != nil {
		return err
	}
	packagedTables := append(slices.Clone(requiredStores), ledgerName)
	if err := checkRuntimeIdentity(ctx, tx, expected, packagedTables); err != nil {
		return err
	}
	if err := CheckMigrationLedger(ctx, tx); err != nil {
		return fmt.Errorf("migration ledger readiness: %w", err)
	}
	return checkRuntimeGrants(ctx, tx, expected, packagedTables)
}

func checkRuntimeIdentity(ctx context.Context, tx pgx.Tx, expected string, tables []string) error {
	var dedicatedLogin, membership, ownsObjects, createsSchemaObjects bool
	const statement = `SELECT
		role.rolcanlogin AND NOT role.rolsuper AND current_user = session_user,
		EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members membership WHERE membership.member = role.oid)
			OR EXISTS (SELECT 1 FROM pg_catalog.pg_database database
				WHERE database.datname = pg_catalog.current_database() AND database.datdba = role.oid),
		namespace.nspowner = role.oid OR EXISTS (
			SELECT 1 FROM pg_catalog.pg_class relation
			WHERE relation.relnamespace = namespace.oid AND relation.relowner = role.oid
				AND (relation.relname = ANY($2::text[]) OR (relation.relname = 'issue_history_id_seq' AND relation.relkind = 'S'))
		),
		pg_catalog.has_schema_privilege(namespace.oid, 'CREATE')
	FROM pg_catalog.pg_roles role CROSS JOIN pg_catalog.pg_namespace namespace
	WHERE role.rolname = current_user AND namespace.nspname = $1`
	if err := tx.QueryRow(ctx, statement, expected, tables).Scan(&dedicatedLogin, &membership, &ownsObjects, &createsSchemaObjects); err != nil {
		return errors.New("unable to check the application runtime role")
	}
	switch {
	case !dedicatedLogin:
		return errors.New("the application runtime role must be a dedicated non-superuser login")
	case membership:
		return errors.New("the application runtime role must not have role membership or own the application database")
	case ownsObjects:
		return errors.New("the application runtime role must not own application objects")
	case createsSchemaObjects:
		return errors.New("the application runtime role must not have schema CREATE")
	default:
		return nil
	}
}

func checkRuntimeGrants(ctx context.Context, tx pgx.Tx, expected string, tables []string) error {
	var readableStores int
	var canReadLedger, canWriteLedger, canCreateTrigger bool
	const statement = `SELECT
		count(*) FILTER (WHERE relation.relname <> $3 AND grants.direct_select),
		COALESCE(bool_or(relation.relname = $3 AND grants.direct_select), false),
		COALESCE(bool_or(relation.relname = $3 AND (
			pg_catalog.has_table_privilege(relation.oid, 'INSERT, UPDATE, DELETE, TRUNCATE') OR
			pg_catalog.has_any_column_privilege(relation.oid, 'INSERT, UPDATE')
		)), false),
		COALESCE(bool_or(pg_catalog.has_table_privilege(relation.oid, 'TRIGGER')), false)
	FROM pg_catalog.pg_class relation
	JOIN pg_catalog.pg_namespace namespace ON namespace.oid = relation.relnamespace
	JOIN pg_catalog.pg_roles login ON login.rolname = current_user
	CROSS JOIN LATERAL (
		SELECT EXISTS (
			SELECT 1 FROM pg_catalog.aclexplode(relation.relacl) acl
			WHERE acl.grantee = login.oid AND acl.privilege_type = 'SELECT'
		) AS direct_select
	) grants
	WHERE namespace.nspname = $1 AND relation.relkind IN ('r', 'p') AND relation.relname = ANY($2::text[])`
	if err := tx.QueryRow(ctx, statement, expected, tables, ledgerName).Scan(&readableStores, &canReadLedger, &canWriteLedger, &canCreateTrigger); err != nil {
		return errors.New("unable to check the application runtime grants")
	}
	switch {
	case canWriteLedger:
		return errors.New("the application runtime role must not have migration ledger write privileges")
	case canCreateTrigger:
		return errors.New("the application runtime role must not have TRIGGER on packaged tables")
	case !canReadLedger:
		return errors.New("the application runtime role must have direct SELECT on the migration ledger")
	case readableStores != len(requiredStores):
		return errors.New("the application runtime role must have direct SELECT on all required application stores")
	default:
		return nil
	}
}
