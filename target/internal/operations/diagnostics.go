package operations

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Families of the Check Installation sequence, in run order.
// SR-355-0 c:9f0b5686
const (
	FamilyConfiguration = "Configuration"
	FamilyDatabase      = "Database connection"
	FamilySchema        = "Application schema"
	FamilyLedger        = "Migration ledger"
	FamilyRuntime       = "Runtime role and grants"
	FamilyStores        = "Required stores"
	FamilyAttachments   = "Attachments"
)

// Families lists the check families in their run order.
var Families = []string{FamilyConfiguration, FamilyDatabase, FamilySchema, FamilyLedger, FamilyRuntime, FamilyStores, FamilyAttachments}

// Check names shown on Check Installation and by `mantis diagnose`.
const (
	CheckSchemaSetting       = "Application schema setting names one schema"
	CheckDatabaseURL         = "Runtime database URL is set and selects the application schema"
	CheckConnection          = "Can open a read-only connection to the database"
	CheckServerVersion       = "Database server version"
	CheckMinimumVersion      = "Minimum database version required for MantisBT"
	CheckSupportInformation  = "PostgreSQL version support information availability"
	CheckVersionSupported    = "Version of PostgreSQL is supported"
	CheckSchemaPath          = "search_path and current schema match the application schema"
	CheckLedger              = "Migration ledger matches the packaged migrations"
	CheckRuntimeRole         = "Runtime role is a dedicated login without ownership, membership or schema CREATE"
	CheckRuntimeLedgerGrants = "Runtime role reads the migration ledger without write or TRIGGER privileges"
	CheckStoreGrants         = "Runtime role reads every required application store"
	CheckAttachmentsAbsent   = "Attachment checks not available"
	CheckAttachmentPolicies  = "Attachment upload policies can be read"
	CheckStorageMethod       = "Attachment storage method"
	CheckUploadsAllowed      = "File uploads are allowed"
	CheckMaximumFileSize     = "Maximum file upload size (per file)"
	CheckFileSizeLimit       = "Maximum file upload size is at most the attachment upload request limit"
)

// Status is the outcome of one row of the check report.
type Status string

const (
	StatusPass     Status = "PASS"
	StatusWarn     Status = "WARN"
	StatusFail     Status = "FAIL"
	StatusInfo     Status = "INFO"
	StatusNotRun   Status = "NOT RUN"
	StatusTimedOut Status = "TIMED OUT"
)

// Category classifies a failed check.
// SR-355-0 c:c149464c
type Category string

const (
	CategoryConfiguration  Category = "configuration"
	CategoryUnreachable    Category = "unreachable"
	CategoryAuthentication Category = "authentication refused"
	CategorySchema         Category = "schema mismatch"
	CategoryLedger         Category = "ledger mismatch"
	CategoryRole           Category = "role refused"
	CategoryGrant          Category = "grant missing"
	CategoryVersion        Category = "unsupported database version"
	CategoryTimedOut       Category = "timed out"
)

// CheckResult is one row of the check report. Value is the shown value of an
// information row; Detail is the verbose error message of a failed or warned
// check. Neither ever carries a connection setting.
type CheckResult struct {
	Family   string
	Name     string
	Status   Status
	Category Category
	Value    string
	Detail   string
}

// Verdict is the overall result of one check run.
type Verdict string

const (
	VerdictFailed   Verdict = "failed"
	VerdictWarnings Verdict = "warnings"
	VerdictPassed   Verdict = "passed"
)

// CheckReport is the ordered result of one diagnostics run.
type CheckReport struct {
	Results []CheckResult
	Verdict Verdict
}

// Database begins the read-only transaction of one diagnostics read.
type Database interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// Deployment holds what one diagnostics read needs. A nil Connect connects
// with DatabaseURL directly, as the operator command does.
type Deployment struct {
	DatabaseURL string
	Schema      string
	Connect     func(context.Context) (Database, func(), error)
	Attachments AttachmentPolicyReader
	// Test seams; nil selects the real clock, server version and build.
	Now           func() time.Time
	ServerVersion func(context.Context, pgx.Tx) (string, error)
	BuildInfo     func() (*debug.BuildInfo, bool)
	RunLimit      time.Duration
	CountsLimit   time.Duration
	afterCount    func(string)
}

// RunChecks runs the ordered, read-only check sequence within the run limit.
// SR-355-0 c:9f0b5686 c:c149464c c:79fd4eb6
func (d Deployment) RunChecks(ctx context.Context) CheckReport {
	ctx, cancel := context.WithTimeout(ctx, d.runLimit())
	defer cancel()
	r := &checkRun{ctx: ctx}

	// SR-355-0 c:c149464c a missing or invalid setting fails under configuration.
	r.evaluate(FamilyConfiguration, CheckSchemaSetting, CategoryConfiguration, ValidateSchemaName(d.Schema))
	r.evaluate(FamilyConfiguration, CheckDatabaseURL, CategoryConfiguration, validateDatabaseURL(d.DatabaseURL, d.Schema))
	if !r.stopped {
		r.gate()
	}

	var tx pgx.Tx
	connecting := !r.stopped
	if connecting {
		db, release, err := d.connect(ctx)
		if err == nil {
			defer release()
			// SR-355-0 c:c149464c every check reads in one read-only transaction.
			tx, err = db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		}
		if err != nil {
			r.connectionFailure(err)
		} else {
			defer tx.Rollback(context.Background())
			r.add(CheckResult{Family: FamilyDatabase, Name: CheckConnection, Status: StatusPass})
		}
	}
	if !connecting {
		r.notRun(FamilyDatabase, CheckConnection)
	}
	if tx == nil || r.stopped {
		r.notRun(FamilyDatabase, CheckServerVersion, CheckMinimumVersion, CheckVersionSupported)
	} else if version, err := d.serverVersion()(ctx, tx); err != nil {
		r.fail(FamilyDatabase, CheckServerVersion, CategoryUnreachable, queryFailure{"unable to read the PostgreSQL server version"}, err)
		r.notRun(FamilyDatabase, CheckMinimumVersion, CheckVersionSupported)
	} else {
		r.versionRows(version, d.now())
	}
	r.gate()

	for _, check := range runtimeChecks {
		// A failed check leaves the shared transaction's later checks not run.
		if r.stopped || r.failed {
			r.notRun(check.family, check.name)
			continue
		}
		r.evaluate(check.family, check.name, check.category, check.run(ctx, tx, d.Schema))
	}
	r.gate()

	if r.stopped {
		r.notRun(FamilyAttachments, CheckAttachmentPolicies)
	} else {
		r.attachmentRows(d.Attachments, tx)
	}
	return CheckReport{Results: r.results, Verdict: verdictOf(r.results)}
}

type checkRun struct {
	ctx     context.Context
	results []CheckResult
	failed  bool // a check of the current family failed
	stopped bool // a family failed: later families do not run
}

func (r *checkRun) add(result CheckResult) {
	if result.Status == StatusFail || result.Status == StatusTimedOut {
		r.failed = true
		if result.Status == StatusTimedOut {
			r.stopped = true
		}
	}
	r.results = append(r.results, result)
}

// gate ends a family: a failure in it stops every later family.
// SR-355-0 c:9f0b5686
func (r *checkRun) gate() {
	if r.failed {
		r.stopped = true
	}
}

func (r *checkRun) notRun(family string, names ...string) {
	for _, name := range names {
		r.results = append(r.results, CheckResult{Family: family, Name: name, Status: StatusNotRun})
	}
}

func (r *checkRun) evaluate(family, name string, category Category, err error) {
	if err == nil {
		r.add(CheckResult{Family: family, Name: name, Status: StatusPass})
		return
	}
	r.fail(family, name, category, err, err)
}

// fail reports a failed check; a check stopped by the run limit is timed out,
// and a readiness query that could not run is unreachable. The detail is the
// application's own message, never a driver error that could name a setting.
// SR-355-0 c:c149464c
func (r *checkRun) fail(family, name string, category Category, shown, cause error) {
	result := CheckResult{Family: family, Name: name, Status: StatusFail, Category: category, Detail: shown.Error()}
	var query queryFailure
	switch {
	case r.ctx.Err() != nil || errors.Is(cause, context.DeadlineExceeded):
		result.Status, result.Category, result.Detail = StatusTimedOut, CategoryTimedOut, "the diagnostics run limit was reached"
	case errors.As(shown, &query):
		result.Category = CategoryUnreachable
	}
	r.add(result)
}

func (r *checkRun) connectionFailure(err error) {
	message := "could not connect to the application database"
	category := CategoryUnreachable
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		message += " (SQLSTATE " + pgErr.Code + ")"
		if pgErr.Code == "28P01" || pgErr.Code == "28000" {
			category = CategoryAuthentication
		}
	}
	r.fail(FamilyDatabase, CheckConnection, category, errors.New(message), err)
}

var serverVersionNumber = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]+))?`)

// postgresSupport is legacy check_database_inc.php's end-of-support table.
var postgresSupport = map[string]string{
	"17": "2029-11-08", "16": "2028-11-09", "15": "2027-11-11", "14": "2026-11-12",
	"13": "2025-11-13", "12": "2024-11-14", "11": "2023-11-09", "10": "2022-11-10",
	"9.6": "2021-11-11", "9.5": "2021-02-11", "9.4": "2020-02-13", "9.3": "2018-11-08",
	"9.2": "2017-11-09", "9.1": "2016-10-27", "9.0": "2015-10-15",
}

// versionRows reports the PostgreSQL version rows of the database family.
// SR-355-0 c:9f0b5686
func (r *checkRun) versionRows(version string, now time.Time) {
	r.add(CheckResult{Family: FamilyDatabase, Name: CheckServerVersion, Status: StatusInfo, Value: version})
	match := serverVersionNumber.FindStringSubmatch(version)
	if match == nil {
		unparsed := fmt.Errorf("the PostgreSQL server version %q could not be read", version)
		r.fail(FamilyDatabase, CheckMinimumVersion, CategoryVersion, unparsed, unparsed)
		r.fail(FamilyDatabase, CheckVersionSupported, CategoryVersion, unparsed, unparsed)
		return
	}
	first, _ := strconv.Atoi(match[1])
	second, _ := strconv.Atoi(match[2])
	major := match[1]
	if first < 10 {
		major = match[1] + "." + strconv.Itoa(second)
	}
	if first > 9 || first == 9 && second >= 2 {
		r.add(CheckResult{Family: FamilyDatabase, Name: CheckMinimumVersion, Status: StatusPass})
	} else {
		below := fmt.Errorf("the database version you are using is %s; the minimum requirement for MantisBT on PostgreSQL is 9.2", major)
		r.fail(FamilyDatabase, CheckMinimumVersion, CategoryVersion, below, below)
	}
	supported := false
	if eol, known := postgresSupport[major]; known {
		date, _ := time.ParseInLocation(time.DateOnly, eol, now.Location())
		supported = date.After(now)
	} else {
		newer := first > 17
		assumed := "older than 9.0, so it is assumed to be at end of life"
		if newer {
			assumed = "more recent than 17, so it is assumed to be supported"
		}
		r.add(CheckResult{Family: FamilyDatabase, Name: CheckSupportInformation, Status: StatusWarn,
			Detail: "Release information for version " + major + " is not available; it is " + assumed + "."})
		supported = newer
	}
	if supported {
		r.add(CheckResult{Family: FamilyDatabase, Name: CheckVersionSupported, Status: StatusPass})
		return
	}
	unsupported := fmt.Errorf("PostgreSQL version %s is no longer supported", major)
	r.fail(FamilyDatabase, CheckVersionSupported, CategoryVersion, unsupported, unsupported)
}

// attachmentRows reports the attachment family. SR-355-0 c:79fd4eb6
func (r *checkRun) attachmentRows(reader AttachmentPolicyReader, tx pgx.Tx) {
	if reader == nil {
		r.add(CheckResult{Family: FamilyAttachments, Name: CheckAttachmentsAbsent, Status: StatusInfo,
			Value: "No attachment policy is available to the checks"})
		return
	}
	policies, err := reader.ReadAttachmentPolicies(r.ctx, tx)
	if err != nil {
		r.fail(FamilyAttachments, CheckAttachmentPolicies, CategoryUnreachable,
			queryFailure{"unable to read the attachment upload policies"}, err)
		return
	}
	r.add(CheckResult{Family: FamilyAttachments, Name: CheckStorageMethod, Status: StatusInfo, Value: policies.StorageMethod})
	for _, project := range policies.Projects {
		suffix := " (project " + project.Name + ")"
		allowed := project.Policy == nil || project.Policy.Enabled
		r.add(CheckResult{Family: FamilyAttachments, Name: CheckUploadsAllowed + suffix, Status: StatusInfo, Value: yesNo(allowed)})
		if !allowed {
			continue
		}
		limit := DefaultAttachmentFileBytes
		if project.Policy != nil {
			limit = project.Policy.MaxFileBytes
		}
		r.add(CheckResult{Family: FamilyAttachments, Name: CheckMaximumFileSize + suffix, Status: StatusInfo, Value: formatBytes(limit)})
		if limit <= AttachmentRequestLimit {
			r.add(CheckResult{Family: FamilyAttachments, Name: CheckFileSizeLimit + suffix, Status: StatusPass})
			continue
		}
		over := fmt.Errorf("project %s allows %s per file, which is greater than the %s limit of one attachment upload request",
			project.Name, formatBytes(limit), formatBytes(AttachmentRequestLimit))
		r.fail(FamilyAttachments, CheckFileSizeLimit+suffix, CategoryConfiguration, over, over)
	}
}

func yesNo(value bool) string {
	if value {
		return "Yes"
	}
	return "No"
}

// formatBytes formats as legacy check_format_number: thousands separators and "bytes".
func formatBytes(n int64) string {
	digits := strconv.FormatInt(n, 10)
	out := make([]byte, 0, len(digits)+len(digits)/3)
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 && digits[0] != '-' {
			out = append(out, ',')
		}
		out = append(out, digits[i])
	}
	return string(out) + " bytes"
}

func verdictOf(results []CheckResult) Verdict {
	verdict := VerdictPassed
	for _, result := range results {
		switch result.Status {
		case StatusFail, StatusTimedOut:
			return VerdictFailed
		case StatusWarn:
			verdict = VerdictWarnings
		}
	}
	return verdict
}

// Visible returns the rows shown by default or, with showPassed, every row;
// passing and information rows show only with showPassed.
// UR-294-0 c:cec5aab5, SR-355-0 c:79fd4eb6
func (r CheckReport) Visible(showPassed bool) []CheckResult {
	var rows []CheckResult
	for _, result := range r.Results {
		if showPassed || (result.Status != StatusPass && result.Status != StatusInfo) {
			rows = append(rows, result)
		}
	}
	return rows
}

// Sentence is the verdict notice of Check Installation and `mantis diagnose`.
// UR-294-0 c:cec5aab5
func (v Verdict) Sentence() string {
	switch v {
	case VerdictFailed:
		return "Some tests failed. Please review, correct them and run the checks again before using MantisBT."
	case VerdictWarnings:
		return "Some warnings were encountered. Please review and consider correcting these warnings before using MantisBT."
	default:
		return "All tests passed."
	}
}

func validateDatabaseURL(dsn, schema string) error {
	if dsn == "" {
		return errors.New("the runtime database URL is not set")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return errors.New("the runtime database URL is invalid")
	}
	// An invalid schema setting is its own failure; the path is compared only with a valid one.
	if ValidateSchemaName(schema) == nil && config.RuntimeParams["search_path"] != schema {
		return errors.New("the runtime database URL must set the application search_path explicitly")
	}
	return nil
}

// connect opens the database of one read; the operator command connects
// directly with the runtime URL.
func (d Deployment) connect(ctx context.Context) (Database, func(), error) {
	if d.Connect != nil {
		return d.Connect(ctx)
	}
	config, err := pgx.ParseConfig(d.DatabaseURL)
	if err != nil {
		return nil, nil, errors.New("invalid runtime database URL")
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	return conn, func() { conn.Close(context.Background()) }, nil
}

func (d Deployment) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d Deployment) serverVersion() func(context.Context, pgx.Tx) (string, error) {
	if d.ServerVersion != nil {
		return d.ServerVersion
	}
	return func(ctx context.Context, tx pgx.Tx) (string, error) {
		var version string
		err := tx.QueryRow(ctx, "SHOW server_version").Scan(&version)
		return version, err
	}
}

// runLimit is the 300-second limit of one check run (legacy set_time_limit(60 * 5)).
// SR-355-0 c:c149464c
func (d Deployment) runLimit() time.Duration {
	if d.RunLimit > 0 {
		return d.RunLimit
	}
	return 300 * time.Second
}
