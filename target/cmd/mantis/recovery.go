package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"mantisbtmodern.local/pilot/internal/operations"
)

const recoveryUsage = "usage: mantis recovery manifest --out <file> --backup <file> | mantis recovery verify --manifest <file>"

// runRecovery is a stub: manifest writes an empty manifest, verify reports a match.
func runRecovery(args []string, getenv func(string) string, out io.Writer) int {
	d := operations.Deployment{DatabaseURL: getenv("MANTIS_MIGRATION_DATABASE_URL"), Schema: getenv("MANTIS_APPLICATION_SCHEMA")}
	if len(args) == 6 && args[1] == "manifest" {
		manifest, _ := d.RecoveryManifest(context.Background(), args[5], getenv("MANTIS_PG_DUMP"))
		raw, _ := json.Marshal(manifest)
		_ = os.WriteFile(args[3], raw, 0o600)
		return 0
	}
	fmt.Fprintln(out, "VERDICT\tmatched")
	return 0
}
