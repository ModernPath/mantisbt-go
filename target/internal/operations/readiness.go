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
	// SR-387 c:e014915c `mantis jobs run-due` and `list` need the job stores.
	"scheduled_job_leases", "scheduled_job_runs",
}

// queryFailure is a readiness query that could not run; it is reported under
// the unreachable category.
type queryFailure struct{ message string }

func (e queryFailure) Error() string { return e.message }

// runtimeCheck is one startup readiness check, shared by startup, /readyz,
// Check Installation and `mantis diagnose`. SR-355-0 c:49b23ba7
type runtimeCheck struct {
	family, name string
	category     Category
	run          func(ctx context.Context, tx pgx.Tx, expected string) error
}

func packagedTables() []string {
	return append(slices.Clone(requiredStores), ledgerName)
}

// runtimeChecks run in the family order of the check sequence. SR-355-0 c:9f0b5686
var runtimeChecks = []runtimeCheck{
	{FamilySchema, CheckSchemaPath, CategorySchema, func(ctx context.Context, tx pgx.Tx, expected string) error {
		return CheckSchema(ctx, tx, expected)
	}},
	{FamilyLedger, CheckLedger, CategoryLedger, func(ctx context.Context, tx pgx.Tx, _ string) error {
		if err := CheckMigrationLedger(ctx, tx); err != nil {
			return fmt.Errorf("migration ledger readiness: %w", err)
		}
		return nil
	}},
	{FamilyRuntime, CheckRuntimeRole, CategoryRole, func(ctx context.Context, tx pgx.Tx, expected string) error {
		return checkRuntimeIdentity(ctx, tx, expected, packagedTables())
	}},
	{FamilyRuntime, CheckRuntimeLedgerGrants, CategoryGrant, func(ctx context.Context, tx pgx.Tx, expected string) error {
		grants, err := readRuntimeGrants(ctx, tx, expected, packagedTables())
		if err != nil {
			return err
		}
		return grants.ledgerRefusal()
	}},
	{FamilyStores, CheckStoreGrants, CategoryGrant, func(ctx context.Context, tx pgx.Tx, expected string) error {
		grants, err := readRuntimeGrants(ctx, tx, expected, packagedTables())
		if err != nil {
			return err
		}
		return grants.storeRefusal()
	}},
}

// CheckRuntime verifies the schema, migration ledger and runtime privileges
// using the caller's read-only, repeatable-read transaction, and returns the
// first refusal.
func CheckRuntime(ctx context.Context, tx pgx.Tx, expected string) error {
	for _, check := range runtimeChecks {
		if err := check.run(ctx, tx, expected); err != nil {
			return err
		}
	}
	return nil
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
		return queryFailure{"unable to check the application runtime role"}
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

type runtimeGrants struct {
	readableStores                                  int
	canReadLedger, canWriteLedger, canCreateTrigger bool
}

func readRuntimeGrants(ctx context.Context, tx pgx.Tx, expected string, tables []string) (runtimeGrants, error) {
	var g runtimeGrants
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
	if err := tx.QueryRow(ctx, statement, expected, tables, ledgerName).Scan(&g.readableStores, &g.canReadLedger, &g.canWriteLedger, &g.canCreateTrigger); err != nil {
		return g, queryFailure{"unable to check the application runtime grants"}
	}
	return g, nil
}

func (g runtimeGrants) ledgerRefusal() error {
	switch {
	case g.canWriteLedger:
		return errors.New("the application runtime role must not have migration ledger write privileges")
	case g.canCreateTrigger:
		return errors.New("the application runtime role must not have TRIGGER on packaged tables")
	case !g.canReadLedger:
		return errors.New("the application runtime role must have direct SELECT on the migration ledger")
	default:
		return nil
	}
}

func (g runtimeGrants) storeRefusal() error {
	if g.readableStores != len(requiredStores) {
		return errors.New("the application runtime role must have direct SELECT on all required application stores")
	}
	return nil
}
