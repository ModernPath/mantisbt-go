package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"

	"mantisbtmodern.local/pilot/internal/operations"
)

func runReconcile(args []string, getenv func(string) string, out io.Writer) int {
	fs := flag.NewFlagSet("reconcile", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	manifestPath := fs.String("manifest", "", "reconciliation manifest JSON path")
	if err := fs.Parse(args[1:]); err != nil || *manifestPath == "" {
		return 2
	}
	raw, err := os.ReadFile(*manifestPath)
	if err != nil {
		return 1
	}
	var manifest operations.ReconcileManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return 1
	}
	pool, err := openReadyDatabase(context.Background(), getenv("MANTIS_PILOT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"))
	if err != nil {
		return 1
	}
	defer pool.Close()

	report, err := operations.Reconcile(context.Background(), pool, manifest)
	if err != nil {
		return 1
	}
	_ = json.NewEncoder(out).Encode(report)
	if !report.OK {
		return 1
	}
	return 0
}
