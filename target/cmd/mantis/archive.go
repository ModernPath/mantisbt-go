package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/operations"
)

func runArchive(args []string, out io.Writer) int {
	if len(args) < 2 {
		return 2
	}
	switch args[1] {
	case "export":
		fs := flag.NewFlagSet("archive export", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		dsn := fs.String("source-dsn", "", "legacy source PostgreSQL DSN")
		dispPath := fs.String("dispositions", "", "owner dispositions JSON path")
		outDir := fs.String("out", "", "archive output directory")
		if err := fs.Parse(args[2:]); err != nil || *dsn == "" || *dispPath == "" || *outDir == "" {
			return 2
		}
		raw, err := os.ReadFile(*dispPath)
		if err != nil {
			return 1
		}
		var disp operations.ArchiveDispositions
		if err := json.Unmarshal(raw, &disp); err != nil {
			return 1
		}
		pool, err := pgxpool.New(context.Background(), *dsn)
		if err != nil {
			return 1
		}
		defer pool.Close()
		manifest, err := operations.ExportArchive(context.Background(), pool, disp, *outDir)
		if err != nil {
			return 1
		}
		_ = json.NewEncoder(out).Encode(manifest)
		return 0
	case "verify":
		fs := flag.NewFlagSet("archive verify", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		dir := fs.String("dir", "", "archive directory")
		if err := fs.Parse(args[2:]); err != nil || *dir == "" {
			return 2
		}
		if err := operations.VerifyArchive(*dir); err != nil {
			return 1
		}
		_, _ = io.WriteString(out, "ok\n")
		return 0
	default:
		return 2
	}
}
