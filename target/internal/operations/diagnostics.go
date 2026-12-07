package operations

import (
	"context"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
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

// RunChecks runs the ordered, read-only check sequence.
func (d Deployment) RunChecks(ctx context.Context) CheckReport {
	return CheckReport{}
}

// Visible returns the rows shown by default or, with showPassed, every row.
func (r CheckReport) Visible(showPassed bool) []CheckResult {
	return nil
}

// Sentence is the verdict notice of Check Installation and `mantis diagnose`.
func (v Verdict) Sentence() string {
	return ""
}

func (d Deployment) runLimit() time.Duration {
	return 0
}
