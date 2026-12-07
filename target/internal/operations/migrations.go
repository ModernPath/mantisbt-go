package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/migrations"
)

var schemaName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

const ledgerName = "schema_migrations"

// ValidateSchemaName enforces the deployment's single literal schema contract.
func ValidateSchemaName(expected string) error {
	if !schemaName.MatchString(expected) {
		return errors.New("MANTIS_APPLICATION_SCHEMA must name one unquoted lowercase PostgreSQL schema")
	}
	return nil
}

type schemaQuery interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// CheckSchema checks the supplied path and its effective namespace on the
// connected session. Callers must also require an explicit connection path.
func CheckSchema(ctx context.Context, query schemaQuery, expected string) error {
	if err := ValidateSchemaName(expected); err != nil {
		return err
	}
	var path, current string
	const statement = `SELECT pg_catalog.current_setting('search_path'), COALESCE(pg_catalog.current_schema(), '')`
	if err := query.QueryRow(ctx, statement).Scan(&path, &current); err != nil {
		return errors.New("unable to verify the configured PostgreSQL schema")
	}
	if path != expected || current != expected {
		return errors.New("PostgreSQL search_path and current schema must match MANTIS_APPLICATION_SCHEMA")
	}
	return nil
}

type migrationReport struct {
	Mode            string            `json:"mode"`
	InitialVersion  int               `json:"initial_version"`
	PackagedVersion int               `json:"packaged_version"`
	Committed       int               `json:"committed_version"`
	Pending         []migrations.Step `json:"pending"`
	Applied         []migrations.Step `json:"applied"`
	WaitedForLock   bool              `json:"waited_for_lock"`
	Failure         string            `json:"failure,omitempty"`
}

// RunMigration reports the packaged changes or applies pending versions with
// one session-level lock and one transaction per migration.
func RunMigration(ctx context.Context, out io.Writer, command, dsn, expectedSchema string) error {
	if command != "plan" && command != "apply" {
		return errors.New("migration command must be plan or apply")
	}
	if err := ValidateSchemaName(expectedSchema); err != nil {
		return err
	}
	if dsn == "" {
		return errors.New("MANTIS_MIGRATION_DATABASE_URL is required")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return errors.New("invalid MANTIS_MIGRATION_DATABASE_URL")
	}
	if config.RuntimeParams["search_path"] != expectedSchema {
		return errors.New("the migration connection must set the expected PostgreSQL search_path explicitly")
	}
	packaged, err := migrations.Load()
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return errors.New("unable to connect to the migration database")
	}
	defer conn.Close(context.Background())
	if err := CheckSchema(ctx, conn, expectedSchema); err != nil {
		return err
	}
	if err := checkMigrationOwner(ctx, conn, expectedSchema); err != nil {
		return err
	}
	report := migrationReport{Mode: command, PackagedVersion: len(packaged.Steps),
		Pending: []migrations.Step{}, Applied: []migrations.Step{}}
	if command == "apply" {
		report.WaitedForLock, err = acquireMigrationLock(ctx, conn)
		if err != nil {
			return errors.New("unable to acquire the migration schema lock")
		}
	}
	initial, err := inspectMigrationLedger(ctx, conn, packaged.Steps)
	if err != nil {
		return err
	}
	report.InitialVersion, report.Committed = initial, initial
	report.Pending = append(report.Pending, packaged.Steps[initial:]...)
	if command == "apply" {
		for _, step := range report.Pending {
			if err := applyMigrationStep(ctx, conn, packaged.LedgerSQL, step); err != nil {
				report.Failure = migrationStepFailure(step, err)
				_ = json.NewEncoder(out).Encode(report)
				return errors.New(report.Failure)
			}
			report.Applied = append(report.Applied, step)
			report.Committed = step.Version
		}
	}
	return json.NewEncoder(out).Encode(report)
}

func checkMigrationOwner(ctx context.Context, query schemaQuery, expected string) error {
	var owns, superuser bool
	const statement = `SELECT namespace.nspowner = person.oid, person.rolsuper
		FROM pg_catalog.pg_namespace namespace CROSS JOIN pg_catalog.pg_roles person
		WHERE namespace.nspname = $1 AND person.rolname = current_user`
	if err := query.QueryRow(ctx, statement, expected).Scan(&owns, &superuser); err != nil || !owns || superuser {
		return errors.New("the migration role must be the non-superuser owner of the expected schema")
	}
	return nil
}

// The lock is tied to this dedicated connection, including across commits.
const migrationLock = `pg_catalog.hashtextextended(pg_catalog.current_database() || ':' || pg_catalog.current_schema() || ':mantis_migrations', 0)`

func acquireMigrationLock(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var available bool
	if err := conn.QueryRow(ctx, `SELECT pg_catalog.pg_try_advisory_lock(`+migrationLock+`)`).Scan(&available); err != nil || available {
		return false, err
	}
	_, err := conn.Exec(ctx, `SELECT pg_catalog.pg_advisory_lock(`+migrationLock+`)`)
	return true, err
}

func inspectMigrationLedger(ctx context.Context, conn *pgx.Conn, steps []migrations.Step) (int, error) {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, errors.New("unable to inspect the migration ledger")
	}
	defer tx.Rollback(ctx)
	version, err := readMigrationLedger(ctx, tx, steps)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, errors.New("unable to finish inspecting the migration ledger")
	}
	return version, nil
}

// CheckMigrationLedger requires the complete packaged history in the caller's
// existing read-only readiness snapshot.
func CheckMigrationLedger(ctx context.Context, tx pgx.Tx) error {
	packaged, err := migrations.Load()
	if err != nil {
		return err
	}
	version, err := readMigrationLedger(ctx, tx, packaged.Steps)
	if err != nil {
		return err
	}
	if version != len(packaged.Steps) {
		return fmt.Errorf("schema version %d differs from packaged version %d", version, len(packaged.Steps))
	}
	return nil
}

func readMigrationLedger(ctx context.Context, tx pgx.Tx, steps []migrations.Step) (int, error) {
	var schema, kind string
	var populated bool
	const catalog = `SELECT namespace.nspname,
		COALESCE((SELECT relation.relkind::text FROM pg_catalog.pg_class relation
			WHERE relation.relnamespace = namespace.oid AND relation.relname = $1), ''),
		EXISTS (SELECT 1 FROM pg_catalog.pg_depend dependency
			WHERE dependency.refclassid = 'pg_catalog.pg_namespace'::pg_catalog.regclass
			AND dependency.refobjid = namespace.oid)
		FROM pg_catalog.pg_namespace namespace WHERE namespace.nspname = pg_catalog.current_schema()`
	if err := tx.QueryRow(ctx, catalog, ledgerName).Scan(&schema, &kind, &populated); err != nil {
		return 0, errors.New("unable to inspect the migration ledger catalog")
	}
	if kind == "" {
		if populated {
			return 0, errors.New("existing schema has no migration ledger")
		}
		return 0, nil
	}
	if kind != "r" {
		return 0, errors.New("the migration ledger must be a table")
	}
	ledger := pgx.Identifier{schema, ledgerName}.Sanitize()
	rows, err := tx.Query(ctx, "SELECT version, name, checksum FROM "+ledger+" ORDER BY version")
	if err != nil {
		return 0, errors.New("unable to read the migration ledger")
	}
	defer rows.Close()
	current := 0
	for rows.Next() {
		var version int
		var name, checksum string
		if err := rows.Scan(&version, &name, &checksum); err != nil {
			return 0, errors.New("invalid migration ledger entry")
		}
		if version != current+1 || version > len(steps) {
			return 0, fmt.Errorf("ledger version %d is outside the packaged migration sequence", version)
		}
		step := steps[current]
		if name != step.Name || checksum != step.Checksum {
			return 0, fmt.Errorf("migration %d checksum or filename differs from the ledger", version)
		}
		current = version
	}
	if err := rows.Err(); err != nil {
		return 0, errors.New("unable to read the migration ledger")
	}
	if current == 0 {
		return 0, errors.New("the migration ledger exists without a committed version")
	}
	return current, nil
}

func applyMigrationStep(ctx context.Context, conn *pgx.Conn, ledgerSQL string, step migrations.Step) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if step.Version == 1 {
		if _, err := tx.Exec(ctx, ledgerSQL); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, step.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES ($1, $2, $3)`,
		step.Version, step.Name, step.Checksum); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func migrationStepFailure(step migrations.Step, err error) string {
	var postgresErr *pgconn.PgError
	if errors.As(err, &postgresErr) {
		return fmt.Sprintf("migration %d %s failed (PostgreSQL %s)", step.Version, step.Name, postgresErr.Code)
	}
	return fmt.Sprintf("migration %d %s failed", step.Version, step.Name)
}
