package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/operations"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

// readinessTimeout is the 2-second limit of one shared readiness check.
const readinessTimeout = 2 * time.Second

// diagnoseOptions holds the test seams of the operator command and the pages;
// zero values select the real clock, server version, build and limits.
type diagnoseOptions struct {
	now              func() time.Time
	serverVersion    func(context.Context, pgx.Tx) (string, error)
	buildInfo        func() (*debug.BuildInfo, bool)
	executable       func() (string, error)
	runLimit         time.Duration
	countsLimit      time.Duration
	readinessTimeout time.Duration
}

func (o diagnoseOptions) deployment(databaseURL, schema string) operations.Deployment {
	return operations.Deployment{DatabaseURL: databaseURL, Schema: schema, Now: o.now, ServerVersion: o.serverVersion,
		BuildInfo: o.buildInfo, RunLimit: o.runLimit, CountsLimit: o.countsLimit}
}

const diagnoseUsage = "usage: mantis diagnose [--passed] [--verbose] | mantis diagnose info | mantis diagnose counts"

// runDiagnose runs `mantis diagnose [info|counts] [--passed] [--verbose]` with
// MANTIS_PILOT_DATABASE_URL and MANTIS_APPLICATION_SCHEMA and returns the exit
// status. The output never contains the database URL or password.
func runDiagnose(args []string, getenv func(string) string, out io.Writer, options diagnoseOptions) int {
	if len(args) == 0 || args[0] != "diagnose" {
		fmt.Fprintln(out, diagnoseUsage)
		return 2
	}
	args = args[1:]
	d := options.deployment(getenv("MANTIS_PILOT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"))
	ctx := context.Background()
	if len(args) == 1 && args[0] == "info" {
		return diagnoseInfo(ctx, d, out, options)
	}
	if len(args) == 1 && args[0] == "counts" {
		return diagnoseCounts(ctx, d, out)
	}
	var passed, verbose bool
	for _, arg := range args {
		switch arg {
		case "--passed":
			passed = true
		case "--verbose":
			verbose = true
		default:
			fmt.Fprintln(out, diagnoseUsage)
			return 2
		}
	}
	// UR-294-0 c:d18d306c the checks and verdict of Check Installation.
	report := d.RunChecks(ctx)
	for _, row := range report.Visible(passed) {
		last := string(row.Category)
		if row.Status == operations.StatusInfo {
			last = row.Value
		}
		fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", row.Status, row.Family, row.Name, last)
		if verbose && row.Detail != "" {
			fmt.Fprintf(out, "DETAIL\t%s\t%s\t%s\n", row.Family, row.Name, row.Detail)
		}
	}
	fmt.Fprintf(out, "VERDICT\t%s\t%s\n", report.Verdict, report.Verdict.Sentence())
	// UR-294-0 c:d18d306c nonzero only for a failed verdict.
	if report.Verdict == operations.VerdictFailed {
		return 1
	}
	return 0
}

// UR-295-0 c:83d9db19 the page facts plus the schema and the artifact path.
func diagnoseInfo(ctx context.Context, d operations.Deployment, out io.Writer, options diagnoseOptions) int {
	facts := d.Installation(ctx)
	executable := options.executable
	if executable == nil {
		executable = os.Executable
	}
	path, err := executable()
	if err != nil {
		path = "unknown"
	}
	for _, fact := range [][2]string{
		{"Build revision", facts.Revision}, {"Build modified", facts.Modified}, {"Go runtime version", facts.GoVersion},
		{"Database driver version", facts.DriverVersion}, {"PostgreSQL server version", facts.ServerVersion},
		{"Migration version", facts.MigrationVersion}, {"Application schema", facts.Schema}, {"Artifact path", path},
	} {
		fmt.Fprintf(out, "%s: %s\n", fact[0], fact[1])
	}
	if !facts.Complete() {
		return 1
	}
	return 0
}

// UR-296-0 c:90176aff and SR-357-0 c:5892dc0f the counts of Database Statistics;
// nonzero when any store failed or timed out.
func diagnoseCounts(ctx context.Context, d operations.Deployment, out io.Writer) int {
	report := d.CountStores(ctx)
	for _, store := range report.Stores {
		value := string(store.Status)
		if store.Status == operations.StoreCounted {
			value = fmt.Sprint(store.Count)
		}
		fmt.Fprintf(out, "STORE\t%s\t%s\n", store.Store, value)
	}
	if !report.Complete() {
		return 1
	}
	return 0
}

type administrators struct{ sessions *identity.Service }

// Administrator answers from Identity's account level (pilot account file).
func (a administrators) Administrator(_ context.Context, actorID string) (bool, error) {
	return a.sessions.Administrator(actorID), nil
}

// attachDiagnostics wires the readiness route and the Administrator
// diagnostics pages of a database-backed deployment. Each diagnostics read
// holds one pooled connection; readiness probes share one in-flight check.
func attachDiagnostics(handler *web.Server, pool *pgxpool.Pool, sessions *identity.Service, databaseURL, schema string, options diagnoseOptions) {
	timeout := options.readinessTimeout
	if timeout == 0 {
		timeout = readinessTimeout
	}
	// SR-355-0 c:49b23ba7 the startup readiness checks, without the version rows.
	handler.AttachReadiness(operations.NewReadinessProbe(func(ctx context.Context) error {
		return checkReadyDatabase(ctx, pool, schema)
	}, timeout))
	d := options.deployment(databaseURL, schema)
	d.Connect = func(context.Context) (operations.Database, func(), error) { return pool, func() {}, nil }
	handler.AttachDiagnostics(administrators{sessions}, d)
}
