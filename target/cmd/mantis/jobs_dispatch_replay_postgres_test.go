package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/jobs"
	"mantisbtmodern.local/pilot/internal/transport/api"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

// The legacy scheduler capture is testdata/legacy_scheduler_run_a.json, the
// byte-identical copy of run-a.json of
// mantisbt_modern/docs/showcase/legacy-integration-operations-capture/scheduler
// at legacy 3c2f93d64fee9783154415b1aee99f733818601e (digest checked by
// readCapture).
//
// Compared facts (EC-7), from the target's entry point `mantis jobs run-due`:
//   - cli_with_callbacks: two registered jobs named as the legacy fixture
//     callbacks (fixture-first, fixture-second), in registration order. A Go
//     line `<job>\tok` is normalized to the legacy marker `EVENT_CRONJOB: <job>`;
//     the exit statuses are compared as they are.
//   - without_registered_callbacks: an empty registry; exit status and output.
//   - non_cli_with_callbacks: the legacy refusal under PHP CGI corresponds to
//     the web server, which has no job route. Its exit is compared as refused
//     (legacy exit not 0; Go: every GET and POST to /jobs and /api/v1/jobs
//     answers outside 2xx), and its output by the callback markers only (legacy
//     lines starting `EVENT_CRONJOB: `; Go: the registered jobs that ran during
//     the requests). The refusal sentence itself is not compared.

type legacySchedulerDispatch struct {
	Revision                   string    `json:"legacy_revision"`
	CLIWithCallbacks           legacyRun `json:"cli_with_callbacks"`
	WithoutRegisteredCallbacks legacyRun `json:"without_registered_callbacks"`
	NonCLIWithCallbacks        legacyRun `json:"non_cli_with_callbacks"`
}

// dispatchObservation is what the target did, normalized to the capture's terms.
type dispatchObservation struct {
	withCallbacks, withoutCallbacks legacyRun
	webRefused                      bool
	webMarkers                      []string
}

const legacyMarker = "EVENT_CRONJOB: "

var okLine = regexp.MustCompile(`^(\S+)\tok$`)

func normalizeRunDue(code int, output string) legacyRun {
	run := legacyRun{Exit: code, Output: []string{}}
	for _, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		if line == "" {
			continue
		}
		if match := okLine.FindStringSubmatch(line); match != nil {
			line = legacyMarker + match[1]
		}
		run.Output = append(run.Output, line)
	}
	return run
}

func markers(lines []string) []string {
	found := []string{}
	for _, line := range lines {
		if strings.HasPrefix(line, legacyMarker) {
			found = append(found, line)
		}
	}
	return found
}

// observeDispatch runs the target's entry points against a migrated schema.
func observeDispatch(t *testing.T) dispatchObservation {
	t.Helper()
	f := newJobsFixture(t)
	var ran []string
	registry := func() *jobs.Registry {
		r := &jobs.Registry{}
		for _, name := range []string{"fixture-first", "fixture-second"} {
			r.Register(jobs.Job{Name: name, Owner: "Operations", Replaces: "scripts/cronjob.php", Interval: time.Hour, Lease: time.Minute,
				Run: func(context.Context) error { ran = append(ran, name); return nil }})
		}
		return r
	}
	var observed dispatchObservation
	code, out := f.command(t, jobsOptions{registry: registry}, "run-due")
	observed.withCallbacks = normalizeRunDue(code, out)
	code, out = f.command(t, jobsOptions{registry: func() *jobs.Registry { return &jobs.Registry{} }}, "run-due")
	observed.withoutCallbacks = normalizeRunDue(code, out)

	// The web server as main composes it, with the jobs registered in this process.
	hash, err := diagnosticsVerifier()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := identity.New([]identity.Account{{ID: "a", Username: "a", Verifier: string(hash), Enabled: true}}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const authority = "jobs.test:8443"
	handler := api.Mount(web.New(sessions, authority, "https://"+authority), api.New(nil, nil, authority, api.Options{}))
	before := len(ran)
	observed.webRefused = true
	for _, path := range []string{"/jobs", "/api/v1/jobs"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(method, "https://"+authority+path, nil))
			if w.Code >= 200 && w.Code < 300 {
				observed.webRefused = false
			}
		}
	}
	observed.webMarkers = []string{}
	for _, name := range ran[before:] {
		observed.webMarkers = append(observed.webMarkers, legacyMarker+name)
	}
	return observed
}

// compareDispatch returns the capture fields the observation does not agree
// with, in a fixed order; nil when all agree.
// SR-385 c:44836172 the command dispatch agrees with the legacy scheduler capture.
func compareDispatch(capture legacySchedulerDispatch, observed dispatchObservation) []string {
	var failed []string
	check := func(field string, ok bool) {
		if !ok {
			failed = append(failed, field)
		}
	}
	check("cli_with_callbacks.exit", observed.withCallbacks.Exit == capture.CLIWithCallbacks.Exit)
	check("cli_with_callbacks.output", slices.Equal(observed.withCallbacks.Output, capture.CLIWithCallbacks.Output))
	check("without_registered_callbacks.exit", observed.withoutCallbacks.Exit == capture.WithoutRegisteredCallbacks.Exit)
	check("without_registered_callbacks.output", slices.Equal(observed.withoutCallbacks.Output, capture.WithoutRegisteredCallbacks.Output))
	check("non_cli_with_callbacks.exit", observed.webRefused == (capture.NonCLIWithCallbacks.Exit != 0))
	check("non_cli_with_callbacks.output", slices.Equal(observed.webMarkers, markers(capture.NonCLIWithCallbacks.Output)))
	return failed
}

func readSchedulerCapture(t *testing.T) legacySchedulerDispatch {
	t.Helper()
	var capture legacySchedulerDispatch
	readCapture(t, legacySchedulerCapture, legacySchedulerSHA256, &capture)
	return capture
}

// TestCase b4a14e21-efde-476f-9cc0-0988dcbc4078
// SR-385 c:44836172 two registered jobs run in registration order with exit 0,
// no registered job gives exit 0 with no output, and the job runner is not
// reachable from the web server, as in the legacy scheduler capture at 3c2f93d.
func TestJobsRunDueReplayMatchesLegacyScheduler(t *testing.T) {
	capture := readSchedulerCapture(t)
	if capture.Revision != "3c2f93d64fee9783154415b1aee99f733818601e" {
		t.Fatalf("capture revision %q", capture.Revision)
	}
	// SR-385 c:44836172 every compared field agrees.
	if failed := compareDispatch(capture, observeDispatch(t)); failed != nil {
		t.Fatalf("run-due differs from the legacy scheduler capture in %q", failed)
	}
}

// TestCase a9f5120f-0f6c-44ee-b568-96c3067411a8
// SR-385 c:4a40c7ec changing one expected field in the copy of the legacy
// scheduler capture makes the comparison fail and name exactly that field.
func TestJobsRunDueBreakFailsOnChangedField(t *testing.T) {
	observed := observeDispatch(t)
	cases := []struct {
		name, field string
		mutate      func(*legacySchedulerDispatch)
	}{
		{"cli exit", "cli_with_callbacks.exit", func(c *legacySchedulerDispatch) { c.CLIWithCallbacks.Exit = 1 }},
		{"cli order swapped", "cli_with_callbacks.output", func(c *legacySchedulerDispatch) {
			o := c.CLIWithCallbacks.Output
			o[0], o[1] = o[1], o[0]
		}},
		{"cli marker removed", "cli_with_callbacks.output", func(c *legacySchedulerDispatch) { c.CLIWithCallbacks.Output = c.CLIWithCallbacks.Output[:1] }},
		{"cli marker renamed", "cli_with_callbacks.output", func(c *legacySchedulerDispatch) { c.CLIWithCallbacks.Output[1] += "x" }},
		{"idle exit", "without_registered_callbacks.exit", func(c *legacySchedulerDispatch) { c.WithoutRegisteredCallbacks.Exit = 1 }},
		{"idle output added", "without_registered_callbacks.output", func(c *legacySchedulerDispatch) {
			c.WithoutRegisteredCallbacks.Output = append(c.WithoutRegisteredCallbacks.Output, "Done.")
		}},
		{"web exit", "non_cli_with_callbacks.exit", func(c *legacySchedulerDispatch) { c.NonCLIWithCallbacks.Exit = 0 }},
		{"web marker added", "non_cli_with_callbacks.output", func(c *legacySchedulerDispatch) {
			c.NonCLIWithCallbacks.Output = append(c.NonCLIWithCallbacks.Output, legacyMarker+"fixture-first")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			capture := readSchedulerCapture(t)
			// SR-385 c:4a40c7ec the unmutated comparison passes before each change.
			if failed := compareDispatch(capture, observed); failed != nil {
				t.Fatalf("unmutated comparison failed in %q", failed)
			}
			c.mutate(&capture)
			// SR-385 c:4a40c7ec the comparison fails and names exactly the changed field.
			if failed := compareDispatch(capture, observed); !slices.Equal(failed, []string{c.field}) {
				t.Fatalf("comparison failed in %q, want exactly %q", failed, c.field)
			}
		})
	}
}
