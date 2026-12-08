package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/jobs"
	"mantisbtmodern.local/pilot/internal/operations"
)

// jobsFixtureEnv carries a fixture spec to a re-executed test binary, which
// then runs `mantis jobs <command>` as its own process (two runners, signals).
const jobsFixtureEnv = "MANTIS_JOBS_FIXTURE"

func TestMain(m *testing.M) {
	if raw := os.Getenv(jobsFixtureEnv); raw != "" {
		os.Exit(jobsFixtureProcess(raw))
	}
	os.Exit(m.Run())
}

// fixtureJob is one fixture job. Behavior is ok, error, panic, block (waits
// for its context, at most 3 seconds) or ignore (sleeps without reading its
// context).
type fixtureJob struct {
	Name       string `json:"name"`
	Behavior   string `json:"behavior"`
	SleepMS    int    `json:"sleep_ms"`
	IntervalMS int64  `json:"interval_ms"`
	LeaseMS    int64  `json:"lease_ms"`
}

// fixtureSpec registers its jobs in order. Each run writes its name to
// Dir/ran and Dir/<name>.started, and holds Dir/<name>.lock while it runs; a
// run that finds the lock held writes its name to Dir/overlap.
type fixtureSpec struct {
	Dir       string       `json:"dir"`
	Jobs      []fixtureJob `json:"jobs"`
	Command   string       `json:"command,omitempty"`
	StartFile string       `json:"start_file,omitempty"`
	Runner    string       `json:"runner,omitempty"`
}

func (spec fixtureSpec) registry() *jobs.Registry {
	registry := &jobs.Registry{}
	for _, job := range spec.Jobs {
		interval, lease := time.Hour, 30*time.Second
		if job.IntervalMS != 0 {
			interval = time.Duration(job.IntervalMS) * time.Millisecond
		}
		if job.LeaseMS != 0 {
			lease = time.Duration(job.LeaseMS) * time.Millisecond
		}
		registry.Register(jobs.Job{Name: job.Name, Owner: "Operations", Replaces: "scripts/cronjob.php",
			Interval: interval, Lease: lease, Run: func(ctx context.Context) error { return spec.run(ctx, job) }})
	}
	return registry
}

// fixtureSecretError is a job error that holds connection settings, which
// the run record must not keep.
const fixtureSecretError = "fixture failed: dial postgresql://fixture:hunter2@db.invalid:5432/app password=hunter2"

func (spec fixtureSpec) run(ctx context.Context, job fixtureJob) error {
	lock := filepath.Join(spec.Dir, job.Name+".lock")
	if file, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
		appendLine(filepath.Join(spec.Dir, "overlap"), job.Name)
	} else {
		file.Close()
		defer os.Remove(lock)
	}
	appendLine(filepath.Join(spec.Dir, "ran"), job.Name)
	appendLine(filepath.Join(spec.Dir, job.Name+".started"), job.Name)
	sleep := time.Duration(job.SleepMS) * time.Millisecond
	switch job.Behavior {
	case "block":
		select {
		case <-ctx.Done():
			appendLine(filepath.Join(spec.Dir, "cancelled"), job.Name)
			return ctx.Err()
		case <-time.After(3 * time.Second):
			return nil
		}
	case "ignore":
		time.Sleep(sleep)
		return nil
	}
	select {
	case <-time.After(sleep):
	case <-ctx.Done():
		return ctx.Err()
	}
	switch job.Behavior {
	case "error":
		return errors.New(fixtureSecretError)
	case "panic":
		panic("fixture panic: " + fixtureSecretError)
	}
	return nil
}

func appendLine(path, line string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintln(file, line)
}

func readLines(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Fields(string(raw))
}

func countOf(lines []string, name string) int {
	n := 0
	for _, line := range lines {
		if line == name {
			n++
		}
	}
	return n
}

// jobsFixtureProcess is the re-executed test binary: `mantis jobs <command>`
// through the process entry point, with the fixture registry.
func jobsFixtureProcess(raw string) int {
	var spec fixtureSpec
	if err := json.Unmarshal([]byte(raw), &spec); err != nil {
		fmt.Println(err)
		return 3
	}
	if spec.StartFile != "" {
		for {
			if _, err := os.Stat(spec.StartFile); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	return runJobsProcess([]string{"jobs", spec.Command}, jobsOptions{registry: spec.registry, runnerID: spec.Runner})
}

// jobsFixture is a migrated schema whose runtime login has the README's
// runtime grants.
type jobsFixture struct {
	startupFixture
	dsn string
}

func newJobsFixture(t *testing.T) jobsFixture {
	t.Helper()
	f := provisionStartupFixture(t)
	if err := operations.RunMigration(t.Context(), io.Discard, "apply", f.connection(t, f.owner, f.schema), f.schema); err != nil {
		t.Fatal(err)
	}
	f.grantRuntime(t)
	grantJobsRuntime(t, f)
	return jobsFixture{startupFixture: f, dsn: f.connection(t, f.login, f.schema)}
}

// grantJobsRuntime applies the README's runtime grants for the job stores.
func grantJobsRuntime(t *testing.T, f startupFixture) {
	t.Helper()
	f.exec(t, "GRANT SELECT, INSERT, UPDATE ON "+f.schema+".scheduled_job_leases, "+f.schema+".scheduled_job_runs TO "+f.login)
}

func (f jobsFixture) getenv(name string) string {
	switch name {
	case "MANTIS_PILOT_DATABASE_URL":
		return f.dsn
	case "MANTIS_APPLICATION_SCHEMA":
		return f.schema
	}
	return ""
}

// command runs `mantis jobs <command>` in this process.
func (f jobsFixture) command(t *testing.T, options jobsOptions, command string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := runJobsCommand([]string{"jobs", command}, f.getenv, &out, options)
	return code, out.String()
}

// process starts `mantis jobs <spec.Command>` as a separate process.
func (f jobsFixture) process(t *testing.T, spec fixtureSpec) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^$")
	command.Env = append(os.Environ(), jobsFixtureEnv+"="+string(raw),
		"MANTIS_PILOT_DATABASE_URL="+f.dsn, "MANTIS_APPLICATION_SCHEMA="+f.schema)
	var out bytes.Buffer
	command.Stdout, command.Stderr = &out, &out
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	})
	return command, &out
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}

// jobRun is one stored scheduled_job_runs row.
type jobRun struct {
	job, runner, outcome, category, message string
	attempt                                 int
	started, leaseEnd                       time.Time
	finished                                *time.Time
}

func (f jobsFixture) runs(t *testing.T, job string) []jobRun {
	t.Helper()
	rows, err := f.admin.Query(t.Context(), `SELECT job, attempt, runner, started_at, lease_until, finished_at, outcome,
		COALESCE(category, ''), message FROM `+f.schema+`.scheduled_job_runs WHERE job = $1 ORDER BY attempt`, job)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var runs []jobRun
	for rows.Next() {
		var r jobRun
		if err := rows.Scan(&r.job, &r.attempt, &r.runner, &r.started, &r.leaseEnd, &r.finished, &r.outcome, &r.category, &r.message); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return runs
}

// lease returns the lease row's attempt and outcome, or attempt 0 without a row.
func (f jobsFixture) lease(t *testing.T, job string) (int, string) {
	t.Helper()
	var attempt int
	var outcome string
	err := f.admin.QueryRow(t.Context(), `SELECT COALESCE(max(attempt), 0), COALESCE(max(outcome), '')
		FROM `+f.schema+`.scheduled_job_leases WHERE job = $1`, job).Scan(&attempt, &outcome)
	if err != nil {
		t.Fatal(err)
	}
	return attempt, outcome
}

func (f jobsFixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := f.admin.QueryRow(t.Context(), "SELECT count(*) FROM "+f.schema+"."+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// waitFor polls until the file exists.
func waitFor(t *testing.T, path string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not appear within %s", path, limit)
}
