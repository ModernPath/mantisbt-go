package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mantisbtmodern.local/pilot/internal/jobs"
	"mantisbtmodern.local/pilot/internal/jobs/inventory"
	jobstore "mantisbtmodern.local/pilot/internal/jobs/postgres"
)

const jobsUsage = "usage: mantis jobs inventory|run-due|list"

// jobsOptions holds the test seams of `mantis jobs`; zero values select the
// packaged inventory, the production registry, a background context and a
// generated runner name.
type jobsOptions struct {
	inventory  func() (inventory.Inventory, error)
	registry   func() *jobs.Registry
	ctx        context.Context
	runnerID   string
	beforeTake func(ctx context.Context, job string)
}

// productionJobs builds the production registry. It is empty in Epic 973:
// the stock legacy installation registers no EVENT_CRONJOB callback, and an
// owning service registers its job here, as a typed call to its application
// operation (EC-1), when it lands.
func productionJobs() *jobs.Registry { return &jobs.Registry{} }

// jobsInventoryColumns are the printed columns, in the order of the row fields.
var jobsInventoryColumns = []string{"ENTRY", "KIND", "LEGACY_STATE", "IDLE_EXIT", "IDLE_OUTPUT", "WEB_EXIT", "WEB_OUTPUT",
	"OUTCOME", "SCHEDULE", "TIMEZONE", "INPUTS", "RETRY", "SIDE_EFFECTS", "OWNER", "DISPOSITION", "LEGACY_SOURCE", "NOTES"}

// runJobs runs `mantis jobs inventory|run-due|list` with the process
// environment and returns the exit status.
func runJobs(args []string, out io.Writer, load func() (inventory.Inventory, error)) int {
	return runJobsCommand(args, os.Getenv, out, jobsOptions{inventory: load})
}

// runJobsProcess runs `mantis jobs` as the process entry point: SIGTERM or
// SIGINT cancels its context, so `run-due` starts no further job and cancels
// the running one (SR-386 c:79bb8ba7).
func runJobsProcess(args []string, options jobsOptions) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	options.ctx = ctx
	return runJobsCommand(args, os.Getenv, os.Stdout, options)
}

// runJobsCommand runs `mantis jobs inventory|run-due|list` and returns the exit
// status. `inventory` reads only the packaged inventory; it needs no database
// or account file. `run-due` and `list` use MANTIS_PILOT_DATABASE_URL and
// MANTIS_APPLICATION_SCHEMA, the runtime connection of the server.
func runJobsCommand(args []string, getenv func(string) string, out io.Writer, options jobsOptions) int {
	if len(args) != 2 || args[0] != "jobs" {
		fmt.Fprintln(out, jobsUsage)
		return 2
	}
	load := options.inventory
	if load == nil {
		load = inventory.Load
	}
	switch args[1] {
	case "inventory":
		return jobsInventory(out, load)
	case "run-due", "list":
		return jobsWithDatabase(args[1], getenv, out, load, options)
	}
	fmt.Fprintln(out, jobsUsage)
	return 2
}

func jobsInventory(out io.Writer, load func() (inventory.Inventory, error)) int {
	inv, err := load()
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// SR-384 c:f0064c71 an invalid row exits 1 with its entry and field, before any row is printed.
	if err := inv.Validate(); err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// UR-318 c:ad6b3cd9 one tab-separated row per entry, in the packaged order.
	var b strings.Builder
	fmt.Fprintf(&b, "LEGACY_REVISION\t%s\n", inv.LegacyRevision)
	b.WriteString(strings.Join(jobsInventoryColumns, "\t") + "\n")
	for _, row := range inv.Rows {
		cells := []string{row.Entry, row.Kind, row.LegacyState,
			exitCell(row.IdleExit), linesCell(row.IdleOutput), exitCell(row.WebExit), linesCell(row.WebOutput),
			row.Outcome, row.Schedule, row.Timezone, row.Inputs, row.Retry, row.SideEffects,
			row.Owner, row.Disposition, strings.Join(row.LegacySrc, " / "), row.Notes}
		b.WriteString(strings.Join(cells, "\t") + "\n")
	}
	io.WriteString(out, b.String())
	return 0
}

// jobsWithDatabase validates the registry and then runs `run-due` or `list`
// against the runtime database.
func jobsWithDatabase(command string, getenv func(string) string, out io.Writer, load func() (inventory.Inventory, error), options jobsOptions) int {
	registry := productionJobs()
	if options.registry != nil {
		registry = options.registry()
	}
	inv, err := load()
	if err == nil {
		err = inv.Validate()
	}
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// SR-385 c:236c279c an invalid registry exits 1 naming the job, before any job runs.
	if err := registry.Validate(func(entry string) bool { _, ok := inv.Row(entry); return ok }); err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	ctx := options.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	databaseURL := getenv("MANTIS_PILOT_DATABASE_URL")
	if databaseURL == "" {
		fmt.Fprintln(out, "MANTIS_PILOT_DATABASE_URL is required")
		return 1
	}
	// The runtime connection with the server's readiness checks (SR-387).
	openCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	pool, err := openReadyDatabase(openCtx, databaseURL, getenv("MANTIS_APPLICATION_SCHEMA"))
	cancel()
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	defer pool.Close()
	store := jobstore.New(pool)
	if command == "list" {
		return jobsList(ctx, out, registry, store)
	}
	runnerID := options.runnerID
	if runnerID == "" {
		runnerID = newRunnerID()
	}
	runner := &jobs.Runner{Registry: registry, Store: store, ID: runnerID, BeforeTake: options.beforeTake}
	results, err := runner.RunDue(ctx)
	status := 0
	// UR-319 c:788e99a2 one line per job run, in registration order.
	for _, result := range results {
		if result.Category == "" {
			fmt.Fprintf(out, "%s\tok\n", result.Job)
			continue
		}
		// SR-385 c:82fae631 a failed job prints its category and the run exits 1.
		fmt.Fprintf(out, "%s\tfailed\t%s\n", result.Job, result.Category)
		status = 1
	}
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	// SR-386 c:79bb8ba7 a signal ends the run with exit 1.
	if errors.Is(ctx.Err(), context.Canceled) {
		return 1
	}
	return status
}

// jobsList prints each registered job's state. UR-319 c:b1cf06eb
func jobsList(ctx context.Context, out io.Writer, registry *jobs.Registry, store jobs.Store) int {
	states, now, err := store.States(ctx)
	if err != nil {
		fmt.Fprintln(out, err)
		return 1
	}
	var b strings.Builder
	b.WriteString("JOB\tOWNER\tREPLACES\tINTERVAL\tLAST_OUTCOME\tLAST_START\tNEXT_DUE\tSTALE\n")
	for _, job := range registry.Jobs() {
		var state *jobs.State
		if s, ok := states[job.Name]; ok {
			state = &s
		}
		listing := jobs.Describe(job, state, now)
		stale := "-"
		if listing.Stale {
			stale = "stale"
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", job.Name, job.Owner, job.Replaces, job.Interval,
			listing.LastOutcome, listing.LastStart, listing.NextDue, stale)
	}
	io.WriteString(out, b.String())
	return 0
}

// newRunnerID names this run-due process in the lease and run records.
func newRunnerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "unknown"
	}
	var suffix [4]byte
	_, _ = rand.Read(suffix[:])
	return fmt.Sprintf("%s/%d/%s", host, os.Getpid(), hex.EncodeToString(suffix[:]))
}

// exitCell prints an entry-point exit status, or `-` on a plugin row.
func exitCell(exit *int) string {
	if exit == nil {
		return "-"
	}
	return strconv.Itoa(*exit)
}

// linesCell prints output lines joined by ` / `, `(empty)` for none, or `-` on a plugin row.
func linesCell(lines *[]string) string {
	switch {
	case lines == nil:
		return "-"
	case len(*lines) == 0:
		return "(empty)"
	}
	return strings.Join(*lines, " / ")
}
