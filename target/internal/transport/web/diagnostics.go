package web

import (
	"context"

	"mantisbtmodern.local/pilot/internal/operations"
)

// Diagnostics paths.
const (
	readinessPath          = "/readyz"
	installationPath       = "/workspace/admin"
	checkInstallationPath  = "/workspace/admin/check"
	databaseStatisticsPath = "/workspace/admin/statistics"
)

// AdministratorAuthority answers whether a verified actor is an Administrator.
type AdministratorAuthority interface {
	Administrator(ctx context.Context, actorID string) (bool, error)
}

// DiagnosticsReader runs the diagnostics reads of the three pages.
type DiagnosticsReader interface {
	RunChecks(context.Context) operations.CheckReport
	Installation(context.Context) operations.Installation
	CountStores(context.Context) operations.CountReport
}

// Readiness answers the readiness probe.
type Readiness interface {
	Ready() bool
}

// AttachDiagnostics enables the Administrator diagnostics pages.
func (s *Server) AttachDiagnostics(administrators AdministratorAuthority, reader DiagnosticsReader) {
}

// AttachReadiness sets the readiness check of GET /readyz.
func (s *Server) AttachReadiness(readiness Readiness) {
}
