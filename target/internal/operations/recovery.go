package operations

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// RecoveryFormatVersion is the format version of a recovery manifest.
const RecoveryFormatVersion = 1

// Family and check names of the recovery commands' own steps; the schema,
// ledger and connection steps reuse the diagnostics names.
const (
	FamilyRecoveryTables  = "Application tables"
	FamilyBackup          = "Backup"
	CheckMigrationURL     = "Migration database URL is set and selects the application schema"
	CheckRecoveryTables   = "Every table of the application schema can be read"
	CheckRecoveryAttached = "Stored attachments can be read"
	CheckBackup           = "Backup written with pg_dump"
)

// RecoveryManifest describes the application schema at one snapshot. Its JSON
// encoding is deterministic: fixed field order, sorted lists, no timestamps.
type RecoveryManifest struct {
	FormatVersion int                   `json:"format_version"`
	Ledger        []RecoveryLedgerEntry `json:"ledger"`
	Tables        []RecoveryTable       `json:"tables"`
	Attachments   []RecoveryAttachment  `json:"attachments"`
}

// RecoveryLedgerEntry is one migration ledger row.
type RecoveryLedgerEntry struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
}

// RecoveryTable is the record count and content digest of one table.
type RecoveryTable struct {
	Name   string `json:"name"`
	Count  int64  `json:"count"`
	Digest string `json:"digest"`
}

// RecoveryAttachment is the size and SHA-256 of one stored attachment.
type RecoveryAttachment struct {
	ID        string  `json:"id"`
	IssueID   string  `json:"issue_id"`
	NoteID    *string `json:"note_id"`
	ByteCount int64   `json:"byte_count"`
	SHA256    string  `json:"sha256"`
}

// RecoveryFailure is the first failed step of a recovery command. Detail is
// the application's own message and never carries a connection setting.
type RecoveryFailure struct {
	Family   string
	Check    string
	Category Category
	Detail   string
}

func (f *RecoveryFailure) Error() string { return f.Detail }

// Table comparison outcomes of verify.
const (
	TableMatched       = "matched"
	TableDiffers       = "differs"
	TableMissing       = "missing from database"
	TableNotInManifest = "not in manifest"
)

// RecoveryLedgerDifference names the first ledger version where a manifest
// and the database differ.
type RecoveryLedgerDifference struct {
	ManifestVersion, DatabaseVersion, FirstDiffering int
}

// RecoveryTableComparison is one table's outcome; a count is nil where the
// table is absent.
type RecoveryTableComparison struct {
	Name                         string
	Status                       string
	ManifestCount, DatabaseCount *int64
	DigestDiffers                bool
}

// RecoveryAttachmentDifference is one attachment whose size or SHA-256 differs.
type RecoveryAttachmentDifference struct {
	ID                       string
	ByteCount, SHA256Differs bool
}

// RecoveryReport is the comparison of a schema with a manifest.
type RecoveryReport struct {
	Ledger              *RecoveryLedgerDifference
	Tables              []RecoveryTableComparison
	ManifestAttachments int
	DatabaseAttachments int
	MissingAttachments  []string
	ExtraAttachments    []string
	ChangedAttachments  []RecoveryAttachmentDifference
}

// AttachmentsMatched reports whether every attachment matched.
func (r RecoveryReport) AttachmentsMatched() bool {
	return len(r.MissingAttachments) == 0 && len(r.ExtraAttachments) == 0 && len(r.ChangedAttachments) == 0
}

// Matched reports whether the ledger, every table and every attachment matched.
func (r RecoveryReport) Matched() bool {
	if r.Ledger != nil || !r.AttachmentsMatched() {
		return false
	}
	for _, table := range r.Tables {
		if table.Status != TableMatched {
			return false
		}
	}
	return true
}

// RecoveryManifest reads the application schema as the migration role in one
// repeatable-read, read-only transaction and, in that transaction's exported
// snapshot while it stays open, runs pg_dump into backupPath.
// SR-382 c:04c4d0cc c:9502a2e9 c:4d6e408d
func (d Deployment) RecoveryManifest(ctx context.Context, backupPath, pgDump string) (RecoveryManifest, error) {
	environment, cleanup, err := pgDumpEnvironment(d.DatabaseURL)
	if err != nil {
		return RecoveryManifest{}, d.configurationFailure()
	}
	defer cleanup()
	var manifest RecoveryManifest
	err = d.readRecovery(ctx, func(ctx context.Context, tx pgx.Tx) error {
		state, failure := readRecoveryState(ctx, tx, d.Schema)
		if failure != nil {
			return failure
		}
		manifest = state
		var snapshot string
		if err := tx.QueryRow(ctx, `SELECT pg_catalog.pg_export_snapshot()`).Scan(&snapshot); err != nil {
			return &RecoveryFailure{FamilyBackup, CheckBackup, CategoryUnreachable, "unable to export the manifest's snapshot"}
		}
		// SR-382 c:4d6e408d connection settings reach pg_dump in its environment only.
		command := exec.CommandContext(ctx, pgDump, "--format=custom", "--no-password",
			"--schema="+d.Schema, "--snapshot="+snapshot, "--file="+backupPath)
		command.Env = append(os.Environ(), environment...)
		if err := command.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return &RecoveryFailure{FamilyBackup, CheckBackup, "", fmt.Sprintf("pg_dump exited with status %d", exit.ExitCode())}
			}
			return &RecoveryFailure{FamilyBackup, CheckBackup, "", "pg_dump could not be run"}
		}
		return nil
	})
	return manifest, err
}

// VerifyRecovery reads the application schema the same way as the manifest,
// requires the packaged ledger, and compares it with the manifest.
// SR-383 c:3158e32b c:d1471f21 c:bf37c4cf c:62b5d287
func (d Deployment) VerifyRecovery(ctx context.Context, manifest RecoveryManifest) (RecoveryReport, error) {
	var report RecoveryReport
	err := d.readRecovery(ctx, func(ctx context.Context, tx pgx.Tx) error {
		state, failure := readRecoveryState(ctx, tx, d.Schema)
		if failure != nil {
			return failure
		}
		report = compareRecovery(manifest, state)
		return nil
	})
	return report, err
}

func (d Deployment) configurationFailure() error {
	if err := ValidateSchemaName(d.Schema); err != nil {
		return &RecoveryFailure{FamilyConfiguration, CheckSchemaSetting, CategoryConfiguration, err.Error()}
	}
	return &RecoveryFailure{FamilyConfiguration, CheckMigrationURL, CategoryConfiguration,
		"MANTIS_MIGRATION_DATABASE_URL must be set, valid and set the application search_path explicitly"}
}

// readRecovery connects as the migration role and runs read in one
// repeatable-read, read-only transaction that writes nothing.
func (d Deployment) readRecovery(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	if ValidateSchemaName(d.Schema) != nil || d.DatabaseURL == "" {
		return d.configurationFailure()
	}
	config, err := pgx.ParseConfig(d.DatabaseURL)
	if err != nil || config.RuntimeParams["search_path"] != d.Schema {
		return d.configurationFailure()
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return connectionRecoveryFailure(err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return connectionRecoveryFailure(err)
	}
	defer tx.Rollback(context.Background())
	return read(ctx, tx)
}

func connectionRecoveryFailure(err error) error {
	failure := &RecoveryFailure{FamilyDatabase, CheckConnection, CategoryUnreachable, "could not connect to the application database"}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		failure.Detail += " (SQLSTATE " + pgErr.Code + ")"
		if pgErr.Code == "28P01" || pgErr.Code == "28000" {
			failure.Category = CategoryAuthentication
		}
	}
	return failure
}

// recoverySettings fixes every session setting that changes a row's text form.
// SR-382 c:04c4d0cc
const recoverySettings = `SELECT pg_catalog.set_config('TimeZone', 'UTC', true), pg_catalog.set_config('DateStyle', 'ISO, YMD', true),
	pg_catalog.set_config('IntervalStyle', 'postgres', true), pg_catalog.set_config('extra_float_digits', '1', true),
	pg_catalog.set_config('bytea_output', 'hex', true)`

// readRecoveryState checks the schema and the packaged ledger, then reads the
// ledger, every ordinary table's count and digest, and each attachment.
func readRecoveryState(ctx context.Context, tx pgx.Tx, schema string) (RecoveryManifest, *RecoveryFailure) {
	state := RecoveryManifest{FormatVersion: RecoveryFormatVersion, Ledger: []RecoveryLedgerEntry{},
		Tables: []RecoveryTable{}, Attachments: []RecoveryAttachment{}}
	if _, err := tx.Exec(ctx, recoverySettings); err != nil {
		return state, &RecoveryFailure{FamilyDatabase, CheckConnection, CategoryUnreachable, "unable to set the recovery read settings"}
	}
	if err := CheckSchema(ctx, tx, schema); err != nil {
		return state, &RecoveryFailure{FamilySchema, CheckSchemaPath, CategorySchema, err.Error()}
	}
	if err := CheckMigrationLedger(ctx, tx); err != nil {
		return state, &RecoveryFailure{FamilyLedger, CheckLedger, CategoryLedger, err.Error()}
	}
	rows, err := tx.Query(ctx, "SELECT version, name, checksum FROM "+pgx.Identifier{schema, ledgerName}.Sanitize()+" ORDER BY version")
	if err == nil {
		state.Ledger, err = pgx.CollectRows(rows, pgx.RowToStructByPos[RecoveryLedgerEntry])
	}
	if err != nil {
		return state, &RecoveryFailure{FamilyLedger, CheckLedger, CategoryUnreachable, "unable to read the migration ledger"}
	}
	rows, err = tx.Query(ctx, `SELECT relation.relname FROM pg_catalog.pg_class relation
		JOIN pg_catalog.pg_namespace namespace ON namespace.oid = relation.relnamespace
		WHERE namespace.nspname = $1 AND relation.relkind = 'r' ORDER BY relation.relname COLLATE "C"`, schema)
	var tables []string
	if err == nil {
		tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		return state, &RecoveryFailure{FamilyRecoveryTables, CheckRecoveryTables, CategoryUnreachable, "unable to list the application tables"}
	}
	for _, table := range tables {
		// SR-382 c:04c4d0cc the rows' text forms sorted in the C collation, joined by newlines.
		entry := RecoveryTable{Name: table}
		err := tx.QueryRow(ctx, `SELECT count(*), pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
			COALESCE(string_agg(t::text, E'\n' ORDER BY t::text COLLATE "C"), ''), 'UTF8')), 'hex') FROM `+
			pgx.Identifier{schema, table}.Sanitize()+` t`).Scan(&entry.Count, &entry.Digest)
		if err != nil {
			return state, tableFailure(err, "table "+table+" cannot be read")
		}
		state.Tables = append(state.Tables, entry)
	}
	rows, err = tx.Query(ctx, `SELECT id::text, issue_id::text, note_id::text, byte_count,
		pg_catalog.encode(pg_catalog.sha256(bytes), 'hex') FROM `+pgx.Identifier{schema, "issue_attachments"}.Sanitize()+` ORDER BY id`)
	if err == nil {
		state.Attachments, err = pgx.CollectRows(rows, pgx.RowToStructByPos[RecoveryAttachment])
	}
	if err != nil {
		return state, tableFailure(err, "the stored attachments cannot be read")
	}
	return state, nil
}

// tableFailure maps a refused read to grant missing and any other failure to
// unreachable. SR-382 c:9502a2e9
func tableFailure(err error, detail string) *RecoveryFailure {
	failure := &RecoveryFailure{FamilyRecoveryTables, CheckRecoveryTables, CategoryUnreachable, detail}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" {
		failure.Category = CategoryGrant
	}
	return failure
}

// compareRecovery compares the ledger first and stops on a difference; then
// tables by name and attachments by ID. SR-383 c:d1471f21 c:bf37c4cf
func compareRecovery(manifest, database RecoveryManifest) RecoveryReport {
	var report RecoveryReport
	if first := firstLedgerDifference(manifest.Ledger, database.Ledger); first != 0 {
		report.Ledger = &RecoveryLedgerDifference{ManifestVersion: ledgerVersion(manifest.Ledger),
			DatabaseVersion: ledgerVersion(database.Ledger), FirstDiffering: first}
		return report
	}
	inDatabase := map[string]RecoveryTable{}
	for _, table := range database.Tables {
		inDatabase[table.Name] = table
	}
	inManifest := map[string]bool{}
	for _, table := range manifest.Tables {
		inManifest[table.Name] = true
		comparison := RecoveryTableComparison{Name: table.Name, ManifestCount: &table.Count}
		current, found := inDatabase[table.Name]
		switch {
		case !found:
			comparison.Status = TableMissing
		case current.Count == table.Count && current.Digest == table.Digest:
			comparison.Status, comparison.DatabaseCount = TableMatched, &current.Count
		default:
			comparison.Status, comparison.DatabaseCount = TableDiffers, &current.Count
			comparison.DigestDiffers = current.Digest != table.Digest
		}
		report.Tables = append(report.Tables, comparison)
	}
	for _, table := range database.Tables {
		if !inManifest[table.Name] {
			report.Tables = append(report.Tables, RecoveryTableComparison{Name: table.Name, Status: TableNotInManifest, DatabaseCount: &table.Count})
		}
	}
	slices.SortStableFunc(report.Tables, func(a, b RecoveryTableComparison) int { return strings.Compare(a.Name, b.Name) })

	report.ManifestAttachments, report.DatabaseAttachments = len(manifest.Attachments), len(database.Attachments)
	stored := map[string]RecoveryAttachment{}
	for _, attachment := range database.Attachments {
		stored[attachment.ID] = attachment
	}
	listed := map[string]bool{}
	for _, attachment := range manifest.Attachments {
		listed[attachment.ID] = true
		current, found := stored[attachment.ID]
		if !found {
			report.MissingAttachments = append(report.MissingAttachments, attachment.ID)
			continue
		}
		difference := RecoveryAttachmentDifference{ID: attachment.ID, ByteCount: current.ByteCount != attachment.ByteCount,
			SHA256Differs: current.SHA256 != attachment.SHA256}
		if difference.ByteCount || difference.SHA256Differs {
			report.ChangedAttachments = append(report.ChangedAttachments, difference)
		}
	}
	for _, attachment := range database.Attachments {
		if !listed[attachment.ID] {
			report.ExtraAttachments = append(report.ExtraAttachments, attachment.ID)
		}
	}
	slices.Sort(report.MissingAttachments)
	slices.Sort(report.ExtraAttachments)
	slices.SortFunc(report.ChangedAttachments, func(a, b RecoveryAttachmentDifference) int { return strings.Compare(a.ID, b.ID) })
	return report
}

// firstLedgerDifference returns the first version where the ledgers differ, or 0.
func firstLedgerDifference(manifest, database []RecoveryLedgerEntry) int {
	for i := 0; i < max(len(manifest), len(database)); i++ {
		switch {
		case i >= len(manifest):
			return database[i].Version
		case i >= len(database):
			return manifest[i].Version
		case manifest[i] != database[i]:
			return min(manifest[i].Version, database[i].Version)
		}
	}
	return 0
}

func ledgerVersion(ledger []RecoveryLedgerEntry) int {
	if len(ledger) == 0 {
		return 0
	}
	return ledger[len(ledger)-1].Version
}

// libpqEnvironment maps each libpq connection keyword to the environment
// variable pg_dump reads it from.
var libpqEnvironment = map[string]string{
	"host": "PGHOST", "hostaddr": "PGHOSTADDR", "port": "PGPORT", "dbname": "PGDATABASE", "database": "PGDATABASE",
	"user": "PGUSER", "password": "PGPASSWORD", "passfile": "PGPASSFILE", "require_auth": "PGREQUIREAUTH",
	"channel_binding": "PGCHANNELBINDING", "service": "PGSERVICE", "servicefile": "PGSERVICEFILE", "options": "PGOPTIONS",
	"application_name": "PGAPPNAME", "sslmode": "PGSSLMODE", "requiressl": "PGREQUIRESSL", "sslnegotiation": "PGSSLNEGOTIATION",
	"sslcompression": "PGSSLCOMPRESSION", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY", "sslcertmode": "PGSSLCERTMODE",
	"sslrootcert": "PGSSLROOTCERT", "sslcrl": "PGSSLCRL", "sslcrldir": "PGSSLCRLDIR", "sslsni": "PGSSLSNI",
	"requirepeer": "PGREQUIREPEER", "ssl_min_protocol_version": "PGSSLMINPROTOCOLVERSION",
	"ssl_max_protocol_version": "PGSSLMAXPROTOCOLVERSION", "gssencmode": "PGGSSENCMODE", "krbsrvname": "PGKRBSRVNAME",
	"gsslib": "PGGSSLIB", "gssdelegation": "PGGSSDELEGATION", "connect_timeout": "PGCONNECT_TIMEOUT",
	"client_encoding": "PGCLIENTENCODING", "target_session_attrs": "PGTARGETSESSIONATTRS", "load_balance_hosts": "PGLOADBALANCEHOSTS",
}

// libpqServiceOnly are libpq keywords with no environment variable; they reach
// pg_dump through a temporary service file readable only by the operator.
var libpqServiceOnly = map[string]bool{
	"keepalives": true, "keepalives_idle": true, "keepalives_interval": true, "keepalives_count": true,
	"tcp_user_timeout": true, "sslpassword": true, "fallback_application_name": true,
}

// pgxOnly are settings of the Go driver or pool that libpq does not have.
var pgxOnly = map[string]bool{
	"search_path": true, "krbspn": true, "statement_cache_capacity": true, "description_cache_capacity": true,
	"default_query_exec_mode": true, "min_read_buffer_size": true,
}

// pgDumpEnvironment carries every libpq parameter of the migration URL into
// pg_dump's environment, never onto its command line. Other runtime
// parameters travel as PGOPTIONS settings. SR-382 c:4d6e408d
func pgDumpEnvironment(dsn string) ([]string, func(), error) {
	none := func() {}
	if dsn == "" {
		return nil, none, errors.New("no migration URL")
	}
	parameters, err := parseConnectionString(dsn)
	if err != nil {
		return nil, none, err
	}
	var environment, options []string
	service := map[string]string{}
	keys := make([]string, 0, len(parameters))
	for key := range parameters {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := parameters[key]
		switch {
		case libpqEnvironment[key] != "" && key != "options":
			environment = append(environment, libpqEnvironment[key]+"="+value)
		case key == "options":
			options = append(options, value)
		case libpqServiceOnly[key]:
			service[key] = value
		case pgxOnly[key] || strings.HasPrefix(key, "pool_"):
		default:
			options = append(options, "-c "+escapeOption(key)+"="+escapeOption(value))
		}
	}
	if len(options) > 0 {
		environment = append(environment, "PGOPTIONS="+strings.Join(options, " "))
	}
	if len(service) == 0 {
		return environment, none, nil
	}
	if _, named := parameters["service"]; named {
		return nil, none, errors.New("a named service cannot be combined with parameters pg_dump reads only from a service file")
	}
	dir, err := os.MkdirTemp("", "mantis-recovery-service-")
	if err != nil {
		return nil, none, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	var file strings.Builder
	file.WriteString("[mantis_recovery]\n")
	for _, key := range keys {
		if value, found := service[key]; found {
			if strings.ContainsAny(value, "\n\r") {
				cleanup()
				return nil, none, errors.New("invalid service parameter")
			}
			file.WriteString(key + "=" + value + "\n")
		}
	}
	path := filepath.Join(dir, "pg_service.conf")
	if err := os.WriteFile(path, []byte(file.String()), 0o600); err != nil {
		cleanup()
		return nil, none, err
	}
	return append(environment, "PGSERVICEFILE="+path, "PGSERVICE=mantis_recovery"), cleanup, nil
}

func escapeOption(value string) string {
	return strings.NewReplacer(`\`, `\\`, " ", `\ `).Replace(value)
}

// parseConnectionString reads a PostgreSQL URI (including several hosts) or a
// keyword/value connection string into libpq keywords.
func parseConnectionString(dsn string) (map[string]string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return parseConnectionURI(dsn)
	}
	return parseKeywordValues(dsn)
}

func parseConnectionURI(dsn string) (map[string]string, error) {
	parameters := map[string]string{}
	rest := dsn[strings.Index(dsn, "://")+3:]
	rest, query, _ := strings.Cut(rest, "?")
	authority, path, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		userinfo := authority[:at]
		authority = authority[at+1:]
		user, password, hasPassword := strings.Cut(userinfo, ":")
		decoded, err := url.PathUnescape(user)
		if err != nil {
			return nil, err
		}
		if decoded != "" {
			parameters["user"] = decoded
		}
		if hasPassword {
			if parameters["password"], err = url.PathUnescape(password); err != nil {
				return nil, err
			}
		}
	}
	if authority != "" {
		var hosts, ports []string
		anyPort := false
		for _, entry := range strings.Split(authority, ",") {
			host, port := entry, ""
			if strings.HasPrefix(entry, "[") {
				end := strings.Index(entry, "]")
				if end < 0 {
					return nil, errors.New("invalid host")
				}
				host, port = entry[1:end], strings.TrimPrefix(entry[end+1:], ":")
			} else if colon := strings.LastIndex(entry, ":"); colon >= 0 {
				host, port = entry[:colon], entry[colon+1:]
			}
			decoded, err := url.PathUnescape(host)
			if err != nil {
				return nil, err
			}
			hosts, ports = append(hosts, decoded), append(ports, port)
			anyPort = anyPort || port != ""
		}
		if strings.Join(hosts, "") != "" {
			parameters["host"] = strings.Join(hosts, ",")
		}
		if anyPort {
			parameters["port"] = strings.Join(ports, ",")
		}
	}
	if path != "" {
		decoded, err := url.PathUnescape(path)
		if err != nil {
			return nil, err
		}
		parameters["dbname"] = decoded
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, err
	}
	for key, list := range values {
		parameters[key] = list[len(list)-1]
	}
	return parameters, nil
}

func parseKeywordValues(dsn string) (map[string]string, error) {
	parameters := map[string]string{}
	s := strings.TrimSpace(dsn)
	for s != "" {
		equals := strings.IndexRune(s, '=')
		if equals <= 0 {
			return nil, errors.New("invalid connection string")
		}
		key := strings.TrimSpace(s[:equals])
		s = strings.TrimLeft(s[equals+1:], " \t\n\r")
		var value strings.Builder
		if strings.HasPrefix(s, "'") {
			s = s[1:]
			closed := false
			for i := 0; i < len(s); i++ {
				switch {
				case s[i] == '\\' && i+1 < len(s):
					i++
					value.WriteByte(s[i])
				case s[i] == '\'':
					s, closed = s[i+1:], true
				default:
					value.WriteByte(s[i])
					continue
				}
				if closed {
					break
				}
			}
			if !closed {
				return nil, errors.New("unterminated quoted value")
			}
		} else {
			end := strings.IndexAny(s, " \t\n\r")
			if end < 0 {
				end = len(s)
			}
			for i := 0; i < end; i++ {
				if s[i] == '\\' && i+1 < end {
					i++
				}
				value.WriteByte(s[i])
			}
			s = s[end:]
		}
		parameters[key] = value.String()
		s = strings.TrimLeft(s, " \t\n\r")
	}
	return parameters, nil
}
