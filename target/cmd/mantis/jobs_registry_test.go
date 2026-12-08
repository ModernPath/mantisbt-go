package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/jobs"
)

// TestCase 65eadddd-323a-41e9-a04a-efe82318dda9
// SR-385 c:236c279c a registry with a duplicate job name, a blank owner, a
// zero or negative interval or lease, or a replaced entry that is not in the
// packaged legacy inventory makes run-due and list exit 1 naming the job, and
// no job runs.
func TestJobsRegistryRefusesInvalidJobs(t *testing.T) {
	ran := 0
	valid := func(name string) jobs.Job {
		return jobs.Job{Name: name, Owner: "Operations", Replaces: "scripts/cronjob.php", Interval: time.Hour, Lease: time.Minute,
			Run: func(context.Context) error { ran++; return nil }}
	}
	// No database is configured: a registry that validates reaches the database step.
	noDatabase := func(string) string { return "" }
	run := func(command string, list ...jobs.Job) (int, string) {
		var out bytes.Buffer
		registry := func() *jobs.Registry {
			r := &jobs.Registry{}
			for _, job := range list {
				r.Register(job)
			}
			return r
		}
		code := runJobsCommand([]string{"jobs", command}, noDatabase, &out, jobsOptions{registry: registry})
		return code, out.String()
	}
	for _, command := range []string{"run-due", "list"} {
		// The valid registry passes validation, so each refusal below is the change's.
		if code, out := run(command, valid("first"), valid("second")); code != 1 || out != "MANTIS_PILOT_DATABASE_URL is required\n" {
			t.Fatalf("%s valid registry: exit %d, output %q", command, code, out)
		}
	}
	change := func(name string, mutate func(*jobs.Job)) jobs.Job {
		job := valid(name)
		mutate(&job)
		return job
	}
	cases := []struct {
		name, want string
		list       []jobs.Job
	}{
		{"duplicate name", "job twice: name", []jobs.Job{valid("twice"), valid("other"), valid("twice")}},
		{"blank name", "job #2: name", []jobs.Job{valid("first"), change(" ", func(*jobs.Job) {})}},
		{"blank owner", "job ownerless: owner", []jobs.Job{valid("first"), change("ownerless", func(j *jobs.Job) { j.Owner = " " })}},
		{"zero interval", "job never: interval", []jobs.Job{change("never", func(j *jobs.Job) { j.Interval = 0 })}},
		{"negative interval", "job backwards: interval", []jobs.Job{change("backwards", func(j *jobs.Job) { j.Interval = -time.Second })}},
		{"zero lease", "job unbounded: lease", []jobs.Job{change("unbounded", func(j *jobs.Job) { j.Lease = 0 })}},
		{"negative lease", "job expired: lease", []jobs.Job{change("expired", func(j *jobs.Job) { j.Lease = -time.Minute })}},
		{"replaced entry not in the inventory", "job unknown: replaces", []jobs.Job{change("unknown", func(j *jobs.Job) { j.Replaces = "scripts/nightly.php" })}},
		{"blank replaced entry", "job orphan: replaces", []jobs.Job{change("orphan", func(j *jobs.Job) { j.Replaces = "" })}},
	}
	for _, c := range cases {
		for _, command := range []string{"run-due", "list"} {
			t.Run(c.name+"/"+command, func(t *testing.T) {
				code, out := run(command, c.list...)
				// SR-385 c:236c279c exit 1 naming the job and its field.
				if code != 1 || out != c.want+"\n" {
					t.Fatalf("exit %d, output %q, want %q", code, out, c.want)
				}
				// SR-385 c:236c279c no job runs.
				if ran != 0 {
					t.Fatalf("%d jobs ran", ran)
				}
			})
		}
	}
	// `mantis jobs inventory` does not read the registry (Epic 972's behavior).
	var out bytes.Buffer
	invalid := func() *jobs.Registry { r := &jobs.Registry{}; r.Register(valid("x")); r.Register(valid("x")); return r }
	if code := runJobsCommand([]string{"jobs", "inventory"}, noDatabase, &out, jobsOptions{registry: invalid}); code != 0 {
		t.Fatalf("inventory with an invalid registry: exit %d", code)
	}
}
