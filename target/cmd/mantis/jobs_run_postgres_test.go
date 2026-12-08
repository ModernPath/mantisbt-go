package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/jobs"
)

func okJobs(names ...string) []fixtureJob {
	var list []fixtureJob
	for _, name := range names {
		list = append(list, fixtureJob{Name: name, Behavior: "ok"})
	}
	return list
}

// TestCase 93ddf4c2-c460-494c-84f3-b0ff1adca8fe
// UR-319 c:788e99a2 due jobs run once each in registration order with one ok
// line each and exit 0; with none due, or none registered, nothing is printed
// and the exit status is 0.
func TestJobsRunDueRunsDueJobsOnceInOrder(t *testing.T) {
	f := newJobsFixture(t)
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: okJobs("first", "second", "third")}
	options := jobsOptions{registry: spec.registry}
	code, out := f.command(t, options, "run-due")
	// UR-319 c:788e99a2 one ok line per due job, in registration order, exit 0.
	if code != 0 || out != "first\tok\nsecond\tok\nthird\tok\n" {
		t.Fatalf("first run: exit %d, output %q", code, out)
	}
	// UR-319 c:788e99a2 each due job ran once, in registration order.
	if ran := readLines(filepath.Join(spec.Dir, "ran")); !slices.Equal(ran, []string{"first", "second", "third"}) {
		t.Fatalf("ran %q", ran)
	}
	// UR-319 c:788e99a2 with no job due, nothing is printed and the exit status is 0.
	code, out = f.command(t, options, "run-due")
	if code != 0 || out != "" {
		t.Fatalf("second run: exit %d, output %q", code, out)
	}
	if ran := readLines(filepath.Join(spec.Dir, "ran")); len(ran) != 3 {
		t.Fatalf("a job that was not due ran: %q", ran)
	}
	// UR-319 c:788e99a2 with none registered (fixture or production registry), nothing is printed, exit 0.
	for name, registry := range map[string]func() *jobs.Registry{"empty": func() *jobs.Registry { return &jobs.Registry{} }, "production": nil} {
		code, out = f.command(t, jobsOptions{registry: registry}, "run-due")
		if code != 0 || out != "" {
			t.Fatalf("%s registry: exit %d, output %q", name, code, out)
		}
	}
}

const listTime = "2006-01-02T15:04:05Z"

// TestCase 6c9eb981-8e20-41f6-888b-752a40ce7312
// UR-319 c:b1cf06eb `mantis jobs list` prints each registered job with its
// owner, replaced legacy entry, interval, last outcome, last start and next
// due time in UTC, and marks a job whose lease expired without a finish as stale.
func TestJobsListShowsStateAndStale(t *testing.T) {
	f := newJobsFixture(t)
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: []fixtureJob{{Name: "done", Behavior: "ok"}, {Name: "broken", Behavior: "error"}}}
	if code, out := f.command(t, jobsOptions{registry: spec.registry}, "run-due"); code != 1 {
		t.Fatalf("run-due: exit %d, output %q", code, out)
	}
	// An expired lease without a finish, and a lease still held.
	f.exec(t, `INSERT INTO `+f.schema+`.scheduled_job_leases (job, attempt, runner, started_at, lease_until) VALUES
		('stuck', 2, 'gone', date_trunc('second', now()) - interval '2 minutes', date_trunc('second', now()) - interval '1 minute'),
		('busy', 1, 'other', date_trunc('second', now()), date_trunc('second', now()) + interval '1 hour')`)
	listed := fixtureSpec{Dir: spec.Dir, Jobs: []fixtureJob{{Name: "done"}, {Name: "broken"}, {Name: "stuck"}, {Name: "busy"}, {Name: "fresh"}}}
	code, out := f.command(t, jobsOptions{registry: listed.registry}, "list")
	if code != 0 {
		t.Fatalf("list: exit %d, output %q", code, out)
	}
	start := func(job string) time.Time {
		var at time.Time
		if err := f.admin.QueryRow(t.Context(), "SELECT started_at FROM "+f.schema+".scheduled_job_leases WHERE job=$1", job).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.UTC()
	}
	busyEnd := start("busy").Add(time.Hour)
	want := strings.Join([]string{
		"JOB\tOWNER\tREPLACES\tINTERVAL\tLAST_OUTCOME\tLAST_START\tNEXT_DUE\tSTALE",
		// UR-319 c:b1cf06eb ok: next due one interval after the attempt's start.
		"done\tOperations\tscripts/cronjob.php\t1h0m0s\tok\t" + start("done").Format(listTime) + "\t" + start("done").Add(time.Hour).Format(listTime) + "\t-",
		// UR-319 c:b1cf06eb failed: due now.
		"broken\tOperations\tscripts/cronjob.php\t1h0m0s\tfailed:error\t" + start("broken").Format(listTime) + "\tnow\t-",
		// UR-319 c:b1cf06eb a lease that expired without a finish is stale and due now.
		"stuck\tOperations\tscripts/cronjob.php\t1h0m0s\trunning\t" + start("stuck").Format(listTime) + "\tnow\tstale",
		// UR-319 c:b1cf06eb a running attempt within its lease is due at the lease end.
		"busy\tOperations\tscripts/cronjob.php\t1h0m0s\trunning\t" + start("busy").Format(listTime) + "\t" + busyEnd.Format(listTime) + "\t-",
		// UR-319 c:b1cf06eb a job that never ran.
		"fresh\tOperations\tscripts/cronjob.php\t1h0m0s\t-\t-\tnow\t-",
	}, "\n") + "\n"
	if out != want {
		t.Fatalf("list output:\n%s\nwant:\n%s", out, want)
	}
}

// TestCase 8bba6350-7075-471c-85ea-6f36d79e748d
// SR-385 c:82fae631 a job that returns an error or panics is recorded as
// failed with its category, the other due jobs still run, run-due prints the
// failure and exits 1, and the failed job is due at the next run.
func TestJobsRunDueIsolatesAndRetriesFailures(t *testing.T) {
	f := newJobsFixture(t)
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: []fixtureJob{{Name: "broken", Behavior: "error"}, {Name: "boom", Behavior: "panic"}, {Name: "fine", Behavior: "ok"}}}
	options := jobsOptions{registry: spec.registry}
	code, out := f.command(t, options, "run-due")
	// SR-385 c:82fae631 the failures are printed with their categories, the other job runs, exit 1.
	if code != 1 || out != "broken\tfailed\terror\nboom\tfailed\tpanic\nfine\tok\n" {
		t.Fatalf("first run: exit %d, output %q", code, out)
	}
	for job, category := range map[string]string{"broken": "error", "boom": "panic"} {
		runs := f.runs(t, job)
		// SR-385 c:82fae631 recorded as failed with its category.
		if len(runs) != 1 || runs[0].outcome != "failed" || runs[0].category != category || runs[0].finished == nil {
			t.Fatalf("%s runs: %+v", job, runs)
		}
		// The recorded message keeps no connection settings.
		if m := runs[0].message; m == "" || strings.Contains(m, "hunter2") || strings.Contains(m, "postgresql://") {
			t.Fatalf("%s message %q", job, m)
		}
	}
	if runs := f.runs(t, "fine"); len(runs) != 1 || runs[0].outcome != "ok" {
		t.Fatalf("fine runs: %+v", runs)
	}
	// SR-385 c:82fae631 the failed jobs are due at the next run; the ok job is not.
	code, out = f.command(t, options, "run-due")
	if code != 1 || out != "broken\tfailed\terror\nboom\tfailed\tpanic\n" {
		t.Fatalf("second run: exit %d, output %q", code, out)
	}
	for _, job := range []string{"broken", "boom"} {
		if runs := f.runs(t, job); len(runs) != 2 || runs[1].attempt != 2 {
			t.Fatalf("%s retried runs: %+v", job, runs)
		}
	}
}

// TestCase 80a5142a-56d7-454d-98bd-c247ca36d886
// SR-386 c:a4e7d380 two run-due processes started together against the same
// database never run two attempts of one job at the same time, and a job one
// of them finished ok within its interval is not run by the other.
func TestJobsConcurrentRunnersNeverOverlapOneJob(t *testing.T) {
	f := newJobsFixture(t)
	for round := 0; round < 3; round++ {
		t.Run(fmt.Sprintf("ok_round_%d", round), func(t *testing.T) {
			dir := t.TempDir()
			var list []fixtureJob
			for i := 0; i < 4; i++ {
				list = append(list, fixtureJob{Name: fmt.Sprintf("ok%d_%d", round, i), Behavior: "ok", SleepMS: 120})
			}
			outputs, codes := runTogether(t, f, fixtureSpec{Dir: dir, Jobs: list, Command: "run-due"})
			// SR-386 c:a4e7d380 no two attempts of one job ran at the same time.
			if overlap := readLines(filepath.Join(dir, "overlap")); overlap != nil {
				t.Fatalf("overlapping attempts: %q", overlap)
			}
			ran := readLines(filepath.Join(dir, "ran"))
			for _, job := range list {
				// SR-386 c:a4e7d380 the job one runner finished ok is not run by the other.
				if n := countOf(ran, job.Name); n != 1 {
					t.Fatalf("%s ran %d times; outputs %q", job.Name, n, outputs)
				}
				if attempt, outcome := f.lease(t, job.Name); attempt != 1 || outcome != "ok" {
					t.Fatalf("%s lease attempt %d outcome %q", job.Name, attempt, outcome)
				}
				if n := strings.Count(outputs[0]+outputs[1], job.Name+"\tok\n"); n != 1 {
					t.Fatalf("%s printed %d times: %q", job.Name, n, outputs)
				}
			}
			if codes[0] != 0 || codes[1] != 0 {
				t.Fatalf("exit statuses %v, outputs %q", codes, outputs)
			}
		})
		t.Run(fmt.Sprintf("failing_round_%d", round), func(t *testing.T) {
			dir := t.TempDir()
			var list []fixtureJob
			for i := 0; i < 3; i++ {
				list = append(list, fixtureJob{Name: fmt.Sprintf("bad%d_%d", round, i), Behavior: "error", SleepMS: 120})
			}
			outputs, _ := runTogether(t, f, fixtureSpec{Dir: dir, Jobs: list, Command: "run-due"})
			// SR-386 c:a4e7d380 a failed job may run again, but never at the same time as its other attempt.
			if overlap := readLines(filepath.Join(dir, "overlap")); overlap != nil {
				t.Fatalf("overlapping attempts: %q (outputs %q)", overlap, outputs)
			}
			for _, job := range list {
				runs := f.runs(t, job.Name)
				for i := 1; i < len(runs); i++ {
					if runs[i-1].finished == nil || runs[i-1].finished.After(runs[i].started) {
						t.Fatalf("%s attempt %d started before attempt %d finished: %+v", job.Name, runs[i].attempt, runs[i-1].attempt, runs)
					}
				}
			}
		})
	}
	// SR-386 c:a4e7d380 within one process, an attempt still running after its
	// timeout (a job that ignores cancellation) is not joined by a new attempt.
	t.Run("same_process", func(t *testing.T) {
		dir := t.TempDir()
		spec := fixtureSpec{Dir: dir, Jobs: []fixtureJob{{Name: "lingering", Behavior: "ignore", SleepMS: 1500, LeaseMS: 300}}}
		options := jobsOptions{registry: spec.registry}
		if code, out := f.command(t, options, "run-due"); code != 1 || out != "lingering\tfailed\ttimeout\n" {
			t.Fatalf("first run: exit %d, output %q", code, out)
		}
		if code, out := f.command(t, options, "run-due"); code != 0 || out != "" {
			t.Fatalf("run while the earlier attempt still runs: exit %d, output %q", code, out)
		}
		if ran := readLines(filepath.Join(dir, "ran")); len(ran) != 1 {
			t.Fatalf("ran %q", ran)
		}
		waitGone(t, filepath.Join(dir, "lingering.lock"), 3*time.Second)
		if code, out := f.command(t, options, "run-due"); code != 1 || out != "lingering\tfailed\ttimeout\n" {
			t.Fatalf("run after the earlier attempt returned: exit %d, output %q", code, out)
		}
		if attempt, _ := f.lease(t, "lingering"); attempt != 2 {
			t.Fatalf("lease attempt %d", attempt)
		}
		waitGone(t, filepath.Join(dir, "lingering.lock"), 3*time.Second)
		if overlap := readLines(filepath.Join(dir, "overlap")); overlap != nil {
			t.Fatalf("overlapping attempts: %q", overlap)
		}
	})
}

func waitGone(t *testing.T, path string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s still exists after %s", path, limit)
}

// runTogether starts two run-due processes that wait for one start file.
func runTogether(t *testing.T, f jobsFixture, spec fixtureSpec) ([2]string, [2]int) {
	t.Helper()
	spec.StartFile = filepath.Join(spec.Dir, "start")
	first, firstOut := f.process(t, spec)
	second, secondOut := f.process(t, spec)
	time.Sleep(200 * time.Millisecond) // both processes are waiting
	if err := os.WriteFile(spec.StartFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	codes := [2]int{exitCode(t, first.Wait()), exitCode(t, second.Wait())}
	return [2]string{firstOut.String(), secondOut.String()}, codes
}

// TestCase f7f628ab-992d-4c8c-9369-e16eb8f2e80c
// SR-386 c:d0547f89 a job whose lease expired without a finish is run by the
// next run-due; its attempt number rises by one and the earlier run is
// recorded as abandoned.
func TestJobsStaleLeaseIsTakenOver(t *testing.T) {
	f := newJobsFixture(t)
	f.exec(t, `INSERT INTO `+f.schema+`.scheduled_job_leases (job, attempt, runner, started_at, lease_until) VALUES
		('stale', 3, 'crashed', now() - interval '2 minutes', now() - interval '1 minute'),
		('held', 1, 'alive', now(), now() + interval '1 hour');
		INSERT INTO `+f.schema+`.scheduled_job_runs (job, attempt, runner, started_at, lease_until, outcome) VALUES
		('stale', 3, 'crashed', now() - interval '2 minutes', now() - interval '1 minute', 'running'),
		('held', 1, 'alive', now(), now() + interval '1 hour', 'running')`)
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: okJobs("stale", "held")}
	code, out := f.command(t, jobsOptions{registry: spec.registry, runnerID: "taker"}, "run-due")
	// SR-386 c:d0547f89 the expired lease is run; the held lease is not.
	if code != 0 || out != "stale\tok\n" {
		t.Fatalf("exit %d, output %q", code, out)
	}
	runs := f.runs(t, "stale")
	// SR-386 c:d0547f89 attempt 3 is abandoned and attempt 4 ran.
	if len(runs) != 2 || runs[0].attempt != 3 || runs[0].outcome != "abandoned" || runs[0].finished == nil ||
		runs[1].attempt != 4 || runs[1].outcome != "ok" || runs[1].runner != "taker" {
		t.Fatalf("stale runs: %+v", runs)
	}
	if attempt, outcome := f.lease(t, "stale"); attempt != 4 || outcome != "ok" {
		t.Fatalf("stale lease attempt %d outcome %q", attempt, outcome)
	}
	if runs := f.runs(t, "held"); len(runs) != 1 || runs[0].outcome != "running" {
		t.Fatalf("held runs: %+v", runs)
	}
}

// TestCase 05bf4fb9-5290-4b3c-bbc7-2c880f602eed
// SR-386 c:90b9a34c a job still running when its lease ends is cancelled and
// recorded as failed with category timeout, and run-due exits 1.
func TestJobsLeaseDeadlineCancelsJob(t *testing.T) {
	f := newJobsFixture(t)
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: []fixtureJob{{Name: "slow", Behavior: "block", LeaseMS: 1500}}}
	began := time.Now()
	code, out := f.command(t, jobsOptions{registry: spec.registry}, "run-due")
	elapsed := time.Since(began)
	// SR-386 c:90b9a34c failed with category timeout, exit 1.
	if code != 1 || out != "slow\tfailed\ttimeout\n" {
		t.Fatalf("exit %d, output %q", code, out)
	}
	// SR-386 c:90b9a34c the job was cancelled, well before it would have returned by itself.
	if cancelled := readLines(filepath.Join(spec.Dir, "cancelled")); !slices.Equal(cancelled, []string{"slow"}) || elapsed > 2500*time.Millisecond {
		t.Fatalf("cancelled %q after %s", cancelled, elapsed)
	}
	runs := f.runs(t, "slow")
	if len(runs) != 1 || runs[0].outcome != "failed" || runs[0].category != "timeout" || runs[0].finished == nil {
		t.Fatalf("runs: %+v", runs)
	}
	// SR-386 c:90b9a34c cancelled at the end of its lease: the attempt finished before the stored lease end.
	if runs[0].finished.After(runs[0].leaseEnd) {
		t.Fatalf("finished %s after its lease end %s", runs[0].finished, runs[0].leaseEnd)
	}
}

// TestCase 2c7a60f9-51e8-459e-85c4-bd81636a0fbc
// SR-386 c:79bb8ba7 on SIGTERM or SIGINT, run-due starts no further job,
// cancels the running job, records it as interrupted and exits 1.
func TestJobsSignalInterruptsRunDue(t *testing.T) {
	f := newJobsFixture(t)
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(signal.String(), func(t *testing.T) {
			dir := t.TempDir()
			blocker, after := "blocker_"+fmt.Sprint(int(signal)), "after_"+fmt.Sprint(int(signal))
			spec := fixtureSpec{Dir: dir, Command: "run-due", Jobs: []fixtureJob{{Name: blocker, Behavior: "block"}, {Name: after, Behavior: "ok"}}}
			process, out := f.process(t, spec)
			waitFor(t, filepath.Join(dir, blocker+".started"), 10*time.Second)
			if err := process.Process.Signal(signal); err != nil {
				t.Fatal(err)
			}
			code := exitCode(t, process.Wait())
			// SR-386 c:79bb8ba7 the running job is interrupted and the run exits 1.
			if code != 1 || out.String() != blocker+"\tfailed\tinterrupted\n" {
				t.Fatalf("exit %d, output %q", code, out.String())
			}
			// SR-386 c:79bb8ba7 the running job was cancelled.
			if cancelled := readLines(filepath.Join(dir, "cancelled")); !slices.Equal(cancelled, []string{blocker}) {
				t.Fatalf("cancelled %q", cancelled)
			}
			// SR-386 c:79bb8ba7 no further job started.
			if ran := readLines(filepath.Join(dir, "ran")); !slices.Equal(ran, []string{blocker}) {
				t.Fatalf("ran %q", ran)
			}
			if attempt, _ := f.lease(t, after); attempt != 0 {
				t.Fatalf("%s took a lease", after)
			}
			// SR-386 c:79bb8ba7 recorded as interrupted.
			if runs := f.runs(t, blocker); len(runs) != 1 || runs[0].outcome != "failed" || runs[0].category != "interrupted" || runs[0].finished == nil {
				t.Fatalf("runs: %+v", runs)
			}
		})
	}
}

// TestCase 545c4d89-640d-4372-93fd-6a18a2d71dd7
// SR-387 c:e014915c each attempt is stored with its job name, attempt number,
// runner, start and finish time and outcome; the README's runtime grants
// suffice for run-due and list; startup refuses before listening when either
// job table or its grant is missing.
func TestJobsStoreAndStartupRequireTables(t *testing.T) {
	f := newJobsFixture(t)
	t.Run("stored_attempt", func(t *testing.T) { jobsStoredAttempt(t, f) })
	t.Run("startup", func(t *testing.T) { jobsStartupRequiresTables(t, f) })
}

func jobsStoredAttempt(t *testing.T, f jobsFixture) {
	spec := fixtureSpec{Dir: t.TempDir(), Jobs: okJobs("stored")}
	before := time.Now()
	// SR-387 c:e014915c run-due and list succeed with the README's runtime grants.
	if code, out := f.command(t, jobsOptions{registry: spec.registry, runnerID: "runner-387"}, "run-due"); code != 0 || out != "stored\tok\n" {
		t.Fatalf("run-due: exit %d, output %q", code, out)
	}
	if code, out := f.command(t, jobsOptions{registry: spec.registry}, "list"); code != 0 || !strings.Contains(out, "\nstored\tOperations\t") {
		t.Fatalf("list: exit %d, output %q", code, out)
	}
	// SR-387 c:e014915c the attempt's job, number, runner, start, finish and outcome.
	runs := f.runs(t, "stored")
	if len(runs) != 1 || runs[0].job != "stored" || runs[0].attempt != 1 || runs[0].runner != "runner-387" ||
		runs[0].outcome != "ok" || runs[0].finished == nil || runs[0].finished.Before(runs[0].started) ||
		runs[0].started.Before(before.Add(-time.Minute)) {
		t.Fatalf("stored run: %+v", runs)
	}
}

func jobsStartupRequiresTables(t *testing.T, f jobsFixture) {
	artifact := buildStartupArtifact(t)
	artifact.checkListener(t, f.dsn, f.schema, "")
	assertRefusal := func(t *testing.T) {
		t.Helper()
		snapshot := f.snapshot(t)
		artifact.checkListener(t, f.dsn, f.schema, "required application stores")
		if f.snapshot(t) != snapshot {
			t.Fatal("startup refusal changed the fixture relations or ledger")
		}
	}
	for _, table := range []string{"scheduled_job_leases", "scheduled_job_runs"} {
		// SR-387 c:e014915c startup refuses before listening without the table's grant.
		t.Run("revoked_"+table, func(t *testing.T) {
			f.exec(t, "REVOKE SELECT ON "+f.schema+"."+table+" FROM "+f.login)
			defer f.exec(t, "GRANT SELECT ON "+f.schema+"."+table+" TO "+f.login)
			assertRefusal(t)
		})
	}
	artifact.checkListener(t, f.dsn, f.schema, "")
	for _, table := range []string{"scheduled_job_runs", "scheduled_job_leases"} {
		// SR-387 c:e014915c startup refuses before listening without the table.
		t.Run("missing_"+table, func(t *testing.T) {
			f.exec(t, "DROP TABLE "+f.schema+"."+table)
			assertRefusal(t)
		})
	}
}

// TestCase 468e5269-270d-40a7-a738-f92a0bf488cf
// SR-386 c:bd679a62 when a first run-due finishes a job after a second has
// started and before the second tries to take that job's lease, the second
// does not run the job if the first finished it ok within its interval, and
// runs it as the next attempt if the first finished it with any other outcome.
func TestJobsRunnerAfterFinishTakesLeaseOnlyWhenDue(t *testing.T) {
	f := newJobsFixture(t)
	for _, c := range []struct {
		name     string
		interval time.Duration
		hold     time.Duration
		first    func() error
		runs     bool
		outcome  string
	}{
		{name: "ok_within_interval", interval: time.Hour, first: func() error { return nil }, runs: false, outcome: "ok"},
		{name: "error", interval: time.Hour, first: func() error { return fmt.Errorf("fixture error") }, runs: true, outcome: "error"},
		{name: "panic", interval: time.Hour, first: func() error { panic("fixture panic") }, runs: true, outcome: "panic"},
		// ok, but its start is more than one interval ago when the second takes.
		{name: "ok_after_interval", interval: 300 * time.Millisecond, hold: 500 * time.Millisecond, first: func() error { return nil }, runs: true, outcome: "ok"},
	} {
		t.Run(c.name, func(t *testing.T) {
			job := "after_" + c.name
			started, release, firstDone, reached := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			firstRegistry := func() *jobs.Registry {
				r := &jobs.Registry{}
				r.Register(jobs.Job{Name: job, Owner: "Operations", Replaces: "scripts/cronjob.php", Interval: c.interval, Lease: 30 * time.Second,
					Run: func(context.Context) error {
						close(started)
						<-release
						time.Sleep(c.hold)
						return c.first()
					}})
				return r
			}
			secondRan := 0
			secondRegistry := func() *jobs.Registry {
				r := &jobs.Registry{}
				r.Register(jobs.Job{Name: job, Owner: "Operations", Replaces: "scripts/cronjob.php", Interval: c.interval, Lease: 30 * time.Second,
					Run: func(context.Context) error { secondRan++; return nil }})
				return r
			}
			var firstCode, secondCode int
			var firstOut, secondOut string
			go func() {
				defer close(firstDone)
				firstCode, firstOut = f.command(t, jobsOptions{registry: firstRegistry, runnerID: "first"}, "run-due")
			}()
			wait := func(ch chan struct{}, what string) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(10 * time.Second):
					t.Fatalf("%s did not happen", what)
				}
			}
			wait(started, "the first runner's start of the job")
			secondDone := make(chan struct{})
			go func() {
				defer close(secondDone)
				// The second runner is held before its take until the first runner's finish committed.
				secondCode, secondOut = f.command(t, jobsOptions{registry: secondRegistry, runnerID: "second",
					beforeTake: func(_ context.Context, name string) {
						if name == job {
							close(reached)
							<-firstDone
						}
					}}, "run-due")
			}()
			wait(reached, "the second runner's take")
			close(release)
			wait(secondDone, "the second runner's end")
			if c.outcome == "ok" && (firstCode != 0 || firstOut != job+"\tok\n") || c.outcome != "ok" && firstOut != job+"\tfailed\t"+c.outcome+"\n" {
				t.Fatalf("first: exit %d, output %q", firstCode, firstOut)
			}
			runs := f.runs(t, job)
			if !c.runs {
				// SR-386 c:bd679a62 finished ok within its interval: the second does not run it.
				if secondRan != 0 || secondCode != 0 || secondOut != "" || len(runs) != 1 {
					t.Fatalf("second ran %d: exit %d, output %q, runs %+v", secondRan, secondCode, secondOut, runs)
				}
				return
			}
			// SR-386 c:bd679a62 any other outcome: the second runs it as the next attempt.
			if secondRan != 1 || secondCode != 0 || secondOut != job+"\tok\n" || len(runs) != 2 || runs[1].attempt != 2 || runs[1].runner != "second" {
				t.Fatalf("second ran %d: exit %d, output %q, runs %+v", secondRan, secondCode, secondOut, runs)
			}
		})
	}
}
