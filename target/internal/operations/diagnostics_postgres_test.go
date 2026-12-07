package operations

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/migrations"
)

var diagnosticsDate = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

type diagnosticsFixture struct {
	migrationFixture
	runtime string
}

// readyDiagnosticsFixture is a migrated schema whose runtime role passes the
// startup readiness checks.
func readyDiagnosticsFixture(t *testing.T) diagnosticsFixture {
	t.Helper()
	f := newMigrationFixture(t)
	if _, err := f.migration(t, "apply", f.ownerDSN); err != nil {
		t.Fatal(err)
	}
	runtime := f.schema + "_app"
	f.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+f.quotedSchema+" TO "+pgx.Identifier{runtime}.Sanitize())
	return diagnosticsFixture{f, runtime}
}

func (f migrationFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f diagnosticsFixture) deployment(version string) Deployment {
	return Deployment{
		DatabaseURL: f.runtimeDSN, Schema: f.schema,
		Now:           func() time.Time { return diagnosticsDate },
		ServerVersion: func(context.Context, pgx.Tx) (string, error) { return version, nil },
	}
}

func (f diagnosticsFixture) dsn(t *testing.T, user, password, path string) string {
	t.Helper()
	u, err := url.Parse(f.runtimeDSN)
	if err != nil {
		t.Fatal(err)
	}
	if password != "" {
		u.User = url.UserPassword(user, password)
	} else {
		u.User = url.User(user)
	}
	q := u.Query()
	q.Set("search_path", path)
	u.RawQuery = q.Encode()
	return u.String()
}

func findResult(report CheckReport, family, name string) (CheckResult, bool) {
	for _, result := range report.Results {
		if result.Family == family && result.Name == name {
			return result, true
		}
	}
	return CheckResult{}, false
}

func familyStatuses(report CheckReport) map[string][]Status {
	statuses := map[string][]Status{}
	for _, result := range report.Results {
		statuses[result.Family] = append(statuses[result.Family], result.Status)
	}
	return statuses
}

func notRunFrom(t *testing.T, report CheckReport, family string) {
	t.Helper()
	later := false
	for _, name := range Families {
		statuses := familyStatuses(report)[name]
		if later {
			if len(statuses) == 0 {
				t.Fatalf("family %s is not reported", name)
			}
			for _, status := range statuses {
				if status != StatusNotRun {
					t.Fatalf("family %s after a failure in %s has status %s", name, family, status)
				}
			}
		}
		if name == family {
			later = true
		}
	}
}

// TestCase 591acda7-ea77-49ae-9113-82e71888e09d
func TestDiagnosticsRunFamiliesInOrderWithVersionRules(t *testing.T) {
	f := readyDiagnosticsFixture(t)

	// SR-355-0 c:9f0b5686 families run in order; a clean run passes.
	report := f.deployment("16.4").RunChecks(context.Background())
	var order []string
	for _, result := range report.Results {
		if len(order) == 0 || order[len(order)-1] != result.Family {
			order = append(order, result.Family)
		}
		if result.Status != StatusPass && result.Status != StatusInfo {
			t.Fatalf("clean run row %s/%s: %s %s", result.Family, result.Name, result.Status, result.Detail)
		}
	}
	if !slices.Equal(order, Families) || report.Verdict != VerdictPassed {
		t.Fatalf("families %v verdict %s", order, report.Verdict)
	}
	if version, _ := findResult(report, FamilyDatabase, CheckServerVersion); version.Status != StatusInfo || version.Value != "16.4" {
		t.Fatalf("server version row = %+v", version)
	}
	if _, found := findResult(report, FamilyDatabase, CheckSupportInformation); found {
		t.Fatal("support information row shown for a version in the support table")
	}

	// SR-355-0 c:9f0b5686 minimum version, support table and end-of-support date.
	for _, tc := range []struct {
		version  string
		now      time.Time
		minimum  Status
		support  Status // "" when the row is absent
		verdict  Verdict
		category Category
	}{
		{"9.1.24", diagnosticsDate, StatusFail, "", VerdictFailed, CategoryVersion},
		{"9.2.24", diagnosticsDate, StatusPass, "", VerdictFailed, CategoryVersion},
		{"9.6.24", diagnosticsDate, StatusPass, "", VerdictFailed, CategoryVersion},
		{"8.4.22", diagnosticsDate, StatusFail, StatusWarn, VerdictFailed, CategoryVersion},
		{"14.15", diagnosticsDate, StatusPass, "", VerdictFailed, CategoryVersion},
		{"14.15", time.Date(2026, 11, 11, 23, 0, 0, 0, time.UTC), StatusPass, "", VerdictPassed, ""},
		{"17.2 (Debian 17.2-1.pgdg120+1)", time.Date(2029, 11, 7, 23, 0, 0, 0, time.UTC), StatusPass, "", VerdictPassed, ""},
		{"17.2", time.Date(2029, 11, 8, 0, 0, 1, 0, time.UTC), StatusPass, "", VerdictFailed, CategoryVersion},
		{"18.1", diagnosticsDate, StatusPass, StatusWarn, VerdictWarnings, ""},
	} {
		t.Run(tc.version+"@"+tc.now.Format(time.DateOnly), func(t *testing.T) {
			d := f.deployment(tc.version)
			d.Now = func() time.Time { return tc.now }
			report := d.RunChecks(context.Background())
			minimum, _ := findResult(report, FamilyDatabase, CheckMinimumVersion)
			support, hasSupport := findResult(report, FamilyDatabase, CheckSupportInformation)
			supported, _ := findResult(report, FamilyDatabase, CheckVersionSupported)
			if minimum.Status != tc.minimum || (tc.support == "") == hasSupport || (hasSupport && support.Status != tc.support) || report.Verdict != tc.verdict {
				t.Fatalf("minimum %s support %v/%s verdict %s", minimum.Status, hasSupport, support.Status, report.Verdict)
			}
			wantSupported := StatusPass
			if tc.category != "" {
				wantSupported = StatusFail
				if supported.Category != tc.category && minimum.Category != tc.category {
					t.Fatalf("version failure category %q/%q", supported.Category, minimum.Category)
				}
				notRunFrom(t, report, FamilyDatabase)
			}
			if tc.version != "9.1.24" && tc.version != "8.4.22" && supported.Status != wantSupported {
				t.Fatalf("supported row %s, want %s", supported.Status, wantSupported)
			}
			if tc.verdict == VerdictWarnings {
				// SR-355-0 c:9f0b5686 a warning stops nothing.
				if attachments := familyStatuses(report)[FamilyAttachments]; len(attachments) == 0 || attachments[0] == StatusNotRun {
					t.Fatal("a warning stopped later families")
				}
			}
		})
	}

	// SR-355-0 c:9f0b5686 a failed family reports every later family as not run.
	f.exec(t, "UPDATE "+f.quotedSchema+".schema_migrations SET checksum=repeat('0',64) WHERE version=1")
	report = f.deployment("16.4").RunChecks(context.Background())
	ledger, _ := findResult(report, FamilyLedger, CheckLedger)
	if ledger.Status != StatusFail || report.Verdict != VerdictFailed {
		t.Fatalf("ledger row %+v verdict %s", ledger, report.Verdict)
	}
	for _, earlier := range []string{FamilyConfiguration, FamilyDatabase, FamilySchema} {
		for _, status := range familyStatuses(report)[earlier] {
			if status == StatusNotRun {
				t.Fatalf("earlier family %s not run", earlier)
			}
		}
	}
	notRunFrom(t, report, FamilyLedger)
}

func reportText(report CheckReport) string {
	return fmt.Sprintf("%+v", report)
}

// TestCase 48f6c390-56fb-4a14-8e5d-7774d128a008
func TestDiagnosticsReadOnlyCategoriesAndRunLimit(t *testing.T) {
	f := readyDiagnosticsFixture(t)

	// SR-355-0 c:c149464c the checks read in one read-only transaction and change nothing.
	before := f.relations(t)
	var writeCode string
	d := f.deployment("16.4")
	d.ServerVersion = func(ctx context.Context, tx pgx.Tx) (string, error) {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return "", err
		}
		_, err = savepoint.Exec(ctx, "CREATE TABLE diagnostics_write_probe ()")
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			writeCode = pgErr.Code
		}
		if err := savepoint.Rollback(ctx); err != nil {
			return "", err
		}
		return "16.4", nil
	}
	if report := d.RunChecks(context.Background()); report.Verdict != VerdictPassed || writeCode != "25006" {
		t.Fatalf("verdict %s, write attempt SQLSTATE %q; want a read-only transaction", report.Verdict, writeCode)
	}
	if after := f.relations(t); !slices.Equal(before, after) {
		t.Fatal("the checks changed the schema")
	}

	// SR-355-0 c:c149464c each failure has one category; no output has the password or URL.
	const password = "diagnostics-password-marker"
	f.exec(t, "ALTER ROLE "+pgx.Identifier{f.runtime}.Sanitize()+" PASSWORD '"+password+"'")
	withPassword := f.dsn(t, f.runtime, password, f.schema)
	missingSchema := f.schema + "_missing"
	runtime, ledger := pgx.Identifier{f.runtime}.Sanitize(), f.quotedSchema+".schema_migrations"
	for _, tc := range []struct {
		name, family, check string
		category            Category
		change              func(*Deployment)
		sql, undo           string
	}{
		{name: "missing_schema_setting", family: FamilyConfiguration, check: CheckSchemaSetting, category: CategoryConfiguration,
			change: func(d *Deployment) { d.Schema = "" }},
		{name: "missing_url", family: FamilyConfiguration, check: CheckDatabaseURL, category: CategoryConfiguration,
			change: func(d *Deployment) { d.DatabaseURL = "" }},
		{name: "url_without_search_path", family: FamilyConfiguration, check: CheckDatabaseURL, category: CategoryConfiguration,
			change: func(d *Deployment) {
				u, _ := url.Parse(withPassword)
				q := u.Query()
				q.Del("search_path")
				u.RawQuery = q.Encode()
				d.DatabaseURL = u.String()
			}},
		{name: "unreachable", family: FamilyDatabase, check: CheckConnection, category: CategoryUnreachable,
			change: func(d *Deployment) {
				d.DatabaseURL = "postgresql://" + url.UserPassword(f.runtime, password).String() + "@127.0.0.1:1/postgres?sslmode=disable&connect_timeout=2&search_path=" + f.schema
			}},
		{name: "authentication_refused", family: FamilyDatabase, check: CheckConnection, category: CategoryAuthentication,
			change: func(d *Deployment) { d.DatabaseURL = f.dsn(t, f.schema+"_nobody", password, f.schema) }},
		{name: "schema_mismatch", family: FamilySchema, check: CheckSchemaPath, category: CategorySchema,
			change: func(d *Deployment) {
				d.Schema = missingSchema
				d.DatabaseURL = f.dsn(t, f.runtime, password, missingSchema)
			}},
		{name: "ledger_mismatch", family: FamilyLedger, check: CheckLedger, category: CategoryLedger,
			sql: "UPDATE " + ledger + " SET checksum=repeat('0',64) WHERE version=1"},
		{name: "role_refused", family: FamilyRuntime, check: CheckRuntimeRole, category: CategoryRole,
			change: func(d *Deployment) { d.DatabaseURL = f.ownerDSN }},
		{name: "ledger_write_grant", family: FamilyRuntime, check: CheckRuntimeLedgerGrants, category: CategoryGrant,
			sql: "GRANT INSERT ON " + ledger + " TO " + runtime, undo: "REVOKE INSERT ON " + ledger + " FROM " + runtime},
		{name: "store_select_missing", family: FamilyStores, check: CheckStoreGrants, category: CategoryGrant,
			sql: "REVOKE SELECT ON " + f.quotedSchema + ".issues FROM " + runtime, undo: "GRANT SELECT ON " + f.quotedSchema + ".issues TO " + runtime},
		{name: "unsupported_version", family: FamilyDatabase, check: CheckVersionSupported, category: CategoryVersion,
			change: func(d *Deployment) {
				d.ServerVersion = func(context.Context, pgx.Tx) (string, error) { return "13.18", nil }
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := f.deployment("16.4")
			d.DatabaseURL = withPassword
			if tc.change != nil {
				tc.change(&d)
			}
			if tc.sql != "" {
				f.exec(t, tc.sql)
				if tc.undo == "" {
					t.Cleanup(func() { f.exec(t, "UPDATE "+ledger+" SET checksum=$1 WHERE version=1", f.packagedChecksum(t)) })
				} else {
					t.Cleanup(func() { f.exec(t, tc.undo) })
				}
			}
			report := d.RunChecks(context.Background())
			result, _ := findResult(report, tc.family, tc.check)
			if result.Status != StatusFail || result.Category != tc.category || report.Verdict != VerdictFailed {
				t.Fatalf("%s/%s = %+v, verdict %s; want FAIL %s", tc.family, tc.check, result, report.Verdict, tc.category)
			}
			failures := 0
			for _, row := range report.Results {
				if row.Status == StatusFail || row.Status == StatusTimedOut {
					failures++
				}
			}
			if failures != 1 {
				t.Fatalf("%d failed rows; want one categorized failure: %+v", failures, report.Results)
			}
			notRunFrom(t, report, tc.family)
			text := reportText(report)
			for _, secret := range []string{password, withPassword, d.DatabaseURL, "127.0.0.1", f.runtime + "@", "postgresql://"} {
				if secret != "" && strings.Contains(text, secret) {
					t.Fatalf("report exposes %q", secret)
				}
			}
		})
	}

	// SR-355-0 c:c149464c a run stops at its limit: the check in progress times out and later checks are not run.
	lock, err := f.admin.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(context.Background(), "LOCK TABLE "+ledger+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	limited := f.deployment("16.4")
	limited.RunLimit = 500 * time.Millisecond
	started := time.Now()
	report := limited.RunChecks(context.Background())
	elapsed := time.Since(started)
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	result, _ := findResult(report, FamilyLedger, CheckLedger)
	if result.Status != StatusTimedOut || result.Category != CategoryTimedOut || report.Verdict != VerdictFailed || elapsed > 5*time.Second {
		t.Fatalf("ledger row under the run limit = %+v, verdict %s after %s", result, report.Verdict, elapsed)
	}
	notRunFrom(t, report, FamilyLedger)
	if limit := (Deployment{}).runLimit(); limit != 300*time.Second {
		t.Fatalf("default run limit %s, want 300s", limit)
	}
}

func (f migrationFixture) packagedChecksum(t *testing.T) string {
	t.Helper()
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	return packaged.Steps[0].Checksum
}

type fakeAttachments struct {
	policies AttachmentPolicies
	err      error
	sawTx    bool
}

func (a *fakeAttachments) ReadAttachmentPolicies(ctx context.Context, tx pgx.Tx) (AttachmentPolicies, error) {
	var one int
	a.sawTx = tx != nil && tx.QueryRow(ctx, "SELECT 1").Scan(&one) == nil
	return a.policies, a.err
}

// TestCase 2c919bf8-a408-40f8-ace2-d7b88eef57be
func TestDiagnosticsAttachmentFamily(t *testing.T) {
	f := readyDiagnosticsFixture(t)
	attachments := func(report CheckReport) []CheckResult {
		var rows []CheckResult
		for _, result := range report.Results {
			if result.Family == FamilyAttachments {
				rows = append(rows, result)
			}
		}
		return rows
	}

	// SR-355-0 c:79fd4eb6 no policy available: one information row, neither pass nor failure.
	report := f.deployment("16.4").RunChecks(context.Background())
	if rows := attachments(report); len(rows) != 1 || rows[0].Name != CheckAttachmentsAbsent || rows[0].Status != StatusInfo || report.Verdict != VerdictPassed {
		t.Fatalf("absent attachment rows = %+v verdict %s", rows, report.Verdict)
	}
	// SR-355-0 c:79fd4eb6 information rows show only with Show passed tests.
	if slices.ContainsFunc(report.Visible(false), func(r CheckResult) bool { return r.Status == StatusInfo || r.Status == StatusPass }) {
		t.Fatal("information or passing rows visible by default")
	}
	if !slices.ContainsFunc(report.Visible(true), func(r CheckResult) bool { return r.Name == CheckAttachmentsAbsent }) {
		t.Fatal("information row hidden with Show passed tests")
	}

	// SR-355-0 c:79fd4eb6 present policy: storage method, uploads per project, per-file limit against 64 MiB.
	reader := &fakeAttachments{policies: AttachmentPolicies{StorageMethod: "database", Projects: []AttachmentProject{
		{Name: "Alpha"},
		{Name: "Beta", Policy: &AttachmentUploadPolicy{Enabled: false, MaxFileBytes: 1 << 40}},
		{Name: "Gamma", Policy: &AttachmentUploadPolicy{Enabled: true, MaxFileBytes: 64 << 20}},
		{Name: "Delta", Policy: &AttachmentUploadPolicy{Enabled: true, MaxFileBytes: 64<<20 + 1}},
	}}}
	d := f.deployment("16.4")
	d.Attachments = reader
	report = d.RunChecks(context.Background())
	type row struct {
		name   string
		status Status
		value  string
	}
	var got []row
	for _, result := range attachments(report) {
		got = append(got, row{result.Name, result.Status, result.Value})
	}
	want := []row{
		{CheckStorageMethod, StatusInfo, "database"},
		{CheckUploadsAllowed + " (project Alpha)", StatusInfo, "Yes"},
		{CheckMaximumFileSize + " (project Alpha)", StatusInfo, "5,242,880 bytes"},
		{CheckFileSizeLimit + " (project Alpha)", StatusPass, ""},
		{CheckUploadsAllowed + " (project Beta)", StatusInfo, "No"},
		{CheckUploadsAllowed + " (project Gamma)", StatusInfo, "Yes"},
		{CheckMaximumFileSize + " (project Gamma)", StatusInfo, "67,108,864 bytes"},
		{CheckFileSizeLimit + " (project Gamma)", StatusPass, ""},
		{CheckUploadsAllowed + " (project Delta)", StatusInfo, "Yes"},
		{CheckMaximumFileSize + " (project Delta)", StatusInfo, "67,108,865 bytes"},
		{CheckFileSizeLimit + " (project Delta)", StatusFail, ""},
	}
	if !slices.Equal(got, want) || !reader.sawTx {
		t.Fatalf("attachment rows = %+v (read in the check transaction: %t)", got, reader.sawTx)
	}
	failed, _ := findResult(report, FamilyAttachments, CheckFileSizeLimit+" (project Delta)")
	if failed.Category != CategoryConfiguration || !strings.Contains(failed.Detail, "Delta") || report.Verdict != VerdictFailed {
		t.Fatalf("Delta failure = %+v verdict %s", failed, report.Verdict)
	}
	visible := report.Visible(false)
	if len(visible) != 1 || visible[0].Name != CheckFileSizeLimit+" (project Delta)" {
		t.Fatalf("default rows = %+v", visible)
	}

	// SR-355-0 c:79fd4eb6 an unreadable policy fails the family.
	d.Attachments = &fakeAttachments{err: errors.New("policy store unavailable")}
	report = d.RunChecks(context.Background())
	if rows := attachments(report); len(rows) != 1 || rows[0].Status != StatusFail || rows[0].Category != CategoryUnreachable {
		t.Fatalf("unreadable policy rows = %+v", rows)
	}
}

// TestCase dad7bda7-cf5e-4945-a0e6-b9e53f95a3b4
func TestStoreCountsReadOneSnapshotWithinLimit(t *testing.T) {
	f := readyDiagnosticsFixture(t)
	f.exec(t, "INSERT INTO "+f.quotedSchema+".projects (id, name, enabled, is_public) VALUES (gen_random_uuid(), 'One', true, true), (gen_random_uuid(), 'Two', true, true)")
	f.exec(t, "CREATE TABLE "+f.quotedSchema+".unlisted_store (id int); GRANT SELECT ON "+f.quotedSchema+".unlisted_store TO "+pgx.Identifier{f.runtime}.Sanitize())
	counts := func(report CountReport) map[string]StoreCount {
		m := map[string]StoreCount{}
		for _, store := range report.Stores {
			m[store.Store] = store
		}
		return m
	}

	// SR-357-0 c:15bfc229 one snapshot: a row committed after the first count is not reflected.
	d := f.deployment("16.4")
	first := ""
	d.afterCount = func(store string) {
		if first == "" {
			first = store
			f.exec(t, "INSERT INTO "+f.quotedSchema+".projects (id, name, enabled, is_public) VALUES (gen_random_uuid(), 'Late', true, true)")
			f.exec(t, "INSERT INTO "+f.quotedSchema+".issue_tags (legacy_tag_id, name) VALUES (1, 'late')")
		}
	}
	report := d.CountStores(context.Background())
	byStore := counts(report)
	if first != "issues" || byStore["projects"].Count != 2 || byStore["issue_tags"].Count != 0 || !report.Complete() {
		t.Fatalf("first %q projects %+v tags %+v complete %t", first, byStore["projects"], byStore["issue_tags"], report.Complete())
	}
	var independent int64
	if err := f.admin.QueryRow(context.Background(), "SELECT count(*) FROM "+f.quotedSchema+".projects").Scan(&independent); err != nil || independent != 3 {
		t.Fatalf("independent count %d %v", independent, err)
	}
	// SR-357-0 c:15bfc229 only the listed stores, in list order; unlisted tables are not listed.
	var names []string
	for _, store := range report.Stores {
		names = append(names, store.Store)
	}
	if !slices.Equal(names, CountedStores()) || slices.Contains(names, "unlisted_store") || names[len(names)-1] != "schema_migrations" {
		t.Fatalf("listed stores = %v", names)
	}

	// SR-357-0 c:15bfc229 the limit stops counting: the store in progress and later stores time out by name.
	lock, err := f.admin.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.Exec(context.Background(), "LOCK TABLE "+f.quotedSchema+".projects IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	limited := f.deployment("16.4")
	limited.CountsLimit = 500 * time.Millisecond
	started := time.Now()
	report = limited.CountStores(context.Background())
	elapsed := time.Since(started)
	if err := lock.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	position := slices.Index(CountedStores(), "projects")
	for i, store := range report.Stores {
		want := StoreCounted
		if i >= position {
			want = StoreTimedOut
		}
		if store.Status != want {
			t.Fatalf("store %s = %s, want %s", store.Store, store.Status, want)
		}
	}
	if report.Complete() || elapsed > 5*time.Second {
		t.Fatalf("limited report complete %t after %s", report.Complete(), elapsed)
	}

	// SR-357-0 c:15bfc229 the limit covers the connection acquire and transaction start.
	acquiring := f.deployment("16.4")
	acquiring.CountsLimit = 200 * time.Millisecond
	acquiring.Connect = func(ctx context.Context) (Database, func(), error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	report = acquiring.CountStores(context.Background())
	if len(report.Stores) != len(CountedStores()) || slices.ContainsFunc(report.Stores, func(s StoreCount) bool { return s.Status != StoreTimedOut }) {
		t.Fatalf("acquire past the limit = %+v", report.Stores)
	}
	if limit := (Deployment{}).countsLimit(); limit != 10*time.Second {
		t.Fatalf("default counts limit %s, want 10s", limit)
	}
}
