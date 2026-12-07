package main

import (
	"context"
	"io"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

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

// runDiagnose runs `mantis diagnose [info|counts] [--passed] [--verbose]` and
// returns the exit status.
func runDiagnose(args []string, getenv func(string) string, out io.Writer, options diagnoseOptions) int {
	return 2
}

// attachDiagnostics wires the readiness route and the Administrator
// diagnostics pages of a database-backed deployment.
func attachDiagnostics(handler *web.Server, pool *pgxpool.Pool, sessions *identity.Service, databaseURL, schema string, options diagnoseOptions) {
}
