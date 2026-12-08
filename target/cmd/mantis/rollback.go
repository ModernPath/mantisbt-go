package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"time"

	"mantisbtmodern.local/pilot/internal/operations"
)

func runRollback(args []string, getenv func(string) string, out io.Writer) int {
	if len(args) < 2 || args[1] != "inventory" {
		return 2
	}
	fs := flag.NewFlagSet("rollback inventory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sinceRaw := fs.String("since", "", "freeze timestamp (RFC3339)")
	baselinePath := fs.String("baseline", "", "baseline manifest JSON path")
	if err := fs.Parse(args[2:]); err != nil || *sinceRaw == "" || *baselinePath == "" {
		return 2
	}
	since, err := time.Parse(time.RFC3339, *sinceRaw)
	if err != nil {
		return 2
	}
	raw, err := os.ReadFile(*baselinePath)
	if err != nil {
		return 1
	}
	var baseline operations.RollbackBaseline
	if err := json.Unmarshal(raw, &baseline); err != nil {
		return 1
	}
	pool, err := openReadyDatabase(context.Background(), getenv("MANTIS_PILOT_DATABASE_URL"), getenv("MANTIS_APPLICATION_SCHEMA"))
	if err != nil {
		return 1
	}
	defer pool.Close()

	rep, err := operations.RollbackInventory(context.Background(), pool, since, baseline)
	if err != nil {
		return 1
	}
	_ = json.NewEncoder(out).Encode(rep)
	return 0
}
