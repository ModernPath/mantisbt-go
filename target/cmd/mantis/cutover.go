package main

import (
	"context"
	"encoding/json"
	"io"

	"mantisbtmodern.local/pilot/internal/operations"
)

func runCutover(args []string, getenv func(string) string, out io.Writer) int {
	if len(args) < 2 || args[1] != "readiness" {
		return 2
	}
	schema := getenv("MANTIS_APPLICATION_SCHEMA")
	pool, err := openReadyDatabase(context.Background(), getenv("MANTIS_PILOT_DATABASE_URL"), schema)
	if err != nil {
		return 1
	}
	defer pool.Close()

	res, err := operations.CanExpand(context.Background(), pool, schema)
	if err != nil {
		return 1
	}
	_ = json.NewEncoder(out).Encode(res)
	if !res.CanExpand {
		return 1
	}
	return 0
}
