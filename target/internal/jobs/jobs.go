// Package jobs runs the installation's scheduled jobs: typed calls to their
// owning services, registered in the composition root and started only by
// `mantis jobs run-due`. Epic 973.
package jobs

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Failure categories of an attempt that did not finish ok.
const (
	CategoryError       = "error"
	CategoryPanic       = "panic"
	CategoryTimeout     = "timeout"
	CategoryInterrupted = "interrupted"
)

// Job is one scheduled outcome: a typed call to its owning service.
type Job struct {
	Name     string
	Owner    string
	Replaces string // the legacy inventory entry it replaces, by its legacy path
	Interval time.Duration
	Lease    time.Duration
	Run      func(context.Context) error
}

// Registry holds the jobs in registration order.
type Registry struct{ jobs []Job }

// Register appends a job.
func (r *Registry) Register(job Job) { r.jobs = append(r.jobs, job) }

// Jobs returns the jobs in registration order.
func (r *Registry) Jobs() []Job { return append([]Job(nil), r.jobs...) }

// ValidationError names the first invalid job and its failing field.
type ValidationError struct{ Job, Field string }

func (e *ValidationError) Error() string { return fmt.Sprintf("job %s: %s", e.Job, e.Field) }

// Validate returns the first invalid job, or nil. known reports whether an
// entry is in the packaged legacy inventory. A job without a name is named
// by its registration position (#n).
// SR-385 c:236c279c a duplicate name, a blank owner, a zero or negative
// interval or lease, or a replaced entry not in the inventory is refused.
func (r *Registry) Validate(known func(entry string) bool) error {
	seen := map[string]bool{}
	for i, job := range r.jobs {
		name := job.Name
		if blank(name) {
			return &ValidationError{Job: fmt.Sprintf("#%d", i+1), Field: "name"}
		}
		field := ""
		switch {
		case seen[name]:
			field = "name"
		case blank(job.Owner):
			field = "owner"
		case job.Interval <= 0:
			field = "interval"
		case job.Lease <= 0:
			field = "lease"
		case blank(job.Replaces) || !known(job.Replaces):
			field = "replaces"
		case job.Run == nil:
			field = "run"
		}
		if field != "" {
			return &ValidationError{Job: name, Field: field}
		}
		seen[name] = true
	}
	return nil
}

func blank(value string) bool {
	return strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\t\r\n")
}

// Attempt is a taken lease.
type Attempt struct {
	Number   int
	Started  time.Time
	LeaseEnd time.Time
}

// State is a job's latest attempt as its lease row holds it.
type State struct {
	Job      string
	Attempt  int
	Runner   string
	Started  time.Time
	LeaseEnd time.Time
	Finished *time.Time
	Outcome  string // ok or failed once finished
	Category string
}

// Store keeps the leases and runs.
type Store interface {
	Take(ctx context.Context, job, runner string, interval, lease time.Duration) (Attempt, bool, error)
	Finish(ctx context.Context, job string, attempt int, category, message string) error
	States(ctx context.Context) (map[string]State, time.Time, error)
}

// Result is one attempt this runner ran; Category is empty for ok.
type Result struct {
	Job      string
	Attempt  int
	Category string
}

// Runner runs the due jobs of a registry.
type Runner struct {
	Registry   *Registry
	Store      Store
	ID         string
	BeforeTake func(ctx context.Context, job string)
}

// running holds the jobs whose attempt is still running in this process. A
// job that ignored its cancellation can still be running after its attempt
// was recorded; no new attempt of it starts in this process until it returned.
var running sync.Map

// cancelMargin is how long before the stored lease end a job is cancelled,
// and how long the runner then waits for it to return before recording the
// attempt: a tenth of the lease, at most 5 seconds. A job that honors its
// cancellation has returned, and its attempt is recorded, before the lease
// ends, so no other runner can take the lease over while it still runs.
func cancelMargin(lease time.Duration) time.Duration {
	return min(lease/10, 5*time.Second)
}

// RunDue runs each due job once in registration order and returns the
// attempts it ran. Cancelling ctx (SIGTERM or SIGINT) starts no further job
// and cancels the running one. An error is a store failure; the results
// before it are returned with it.
func (r *Runner) RunDue(ctx context.Context) ([]Result, error) {
	var results []Result
	for _, job := range r.Registry.Jobs() {
		// SR-386 c:79bb8ba7 after a signal no further job starts.
		if ctx.Err() != nil {
			break
		}
		if r.BeforeTake != nil {
			r.BeforeTake(ctx, job.Name)
			if ctx.Err() != nil {
				break
			}
		}
		// SR-386 c:a4e7d380 no new attempt while an earlier one still runs in this process.
		if _, busy := running.Load(job.Name); busy {
			continue
		}
		before := time.Now()
		// SR-386 c:a4e7d380, c:bd679a62 judging the job due and taking its lease are one step.
		// A signal during the take lets it commit; the job then starts cancelled.
		takeCtx, cancelTake := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		attempt, taken, err := r.Store.Take(takeCtx, job.Name, r.ID, job.Interval, job.Lease)
		cancelTake()
		if err != nil {
			return results, fmt.Errorf("job %s: %w", job.Name, err)
		}
		if !taken {
			continue
		}
		// SR-386 c:90b9a34c the deadline is the stored lease end, less the margin,
		// counted from before the take on this runner's clock.
		deadline := before.Add(attempt.LeaseEnd.Sub(attempt.Started) - cancelMargin(job.Lease))
		category, message := r.run(ctx, job, deadline)
		// The finish is written with a context the cancellation does not cancel.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = r.Store.Finish(finishCtx, job.Name, attempt.Number, category, message)
		cancel()
		results = append(results, Result{Job: job.Name, Attempt: attempt.Number, Category: category})
		if err != nil {
			return results, fmt.Errorf("job %s: %w", job.Name, err)
		}
	}
	return results, nil
}

// run calls the job under its deadline and returns its failure category
// ("" for ok) and a sanitized message.
func (r *Runner) run(ctx context.Context, job Job, deadline time.Time) (string, string) {
	jobCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	type outcome struct {
		err      error
		panicked bool
	}
	done := make(chan outcome, 1)
	running.Store(job.Name, struct{}{})
	go func() {
		var result outcome
		defer func() {
			// SR-385 c:82fae631 a panic is recovered and recorded as panic.
			if recovered := recover(); recovered != nil {
				result = outcome{err: fmt.Errorf("panic: %v", recovered), panicked: true}
			}
			running.Delete(job.Name)
			done <- result
		}()
		result.err = job.Run(jobCtx)
	}()
	var result outcome
	cancelled := false
	select {
	case result = <-done:
		// An error after the cancellation is the cancellation's.
		cancelled = result.err != nil && jobCtx.Err() != nil
	case <-jobCtx.Done():
		cancelled = true
		// Give the cancelled job the margin to return before recording it.
		select {
		case result = <-done:
		case <-time.After(cancelMargin(job.Lease)):
		}
	}
	switch {
	case cancelled && ctx.Err() != nil:
		// SR-386 c:79bb8ba7 a signal cancels the running job: interrupted.
		return CategoryInterrupted, "cancelled by a signal"
	case cancelled:
		// SR-386 c:90b9a34c still running at the end of its lease: timeout.
		return CategoryTimeout, "cancelled at the end of its lease"
	case result.panicked:
		// SR-385 c:82fae631 a panic is recorded as panic.
		return CategoryPanic, Sanitize(result.err.Error())
	case result.err != nil:
		// SR-385 c:82fae631 a job error is recorded as error with a sanitized message.
		return CategoryError, Sanitize(result.err.Error())
	}
	return "", ""
}

var (
	urlPattern      = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)
	passwordPattern = regexp.MustCompile(`(?i)(password|passwd|pwd)\s*[=:]\s*\S+`)
)

// Sanitize removes connection strings and passwords from a job's error
// message, puts it on one line and limits it to 500 characters.
func Sanitize(message string) string {
	message = urlPattern.ReplaceAllString(message, "<redacted>")
	message = passwordPattern.ReplaceAllString(message, "$1=<redacted>")
	message = strings.Join(strings.Fields(message), " ")
	if runes := []rune(message); len(runes) > 500 {
		message = string(runes[:500])
	}
	return message
}

// Listing is one job's row in `mantis jobs list`.
type Listing struct {
	LastOutcome, LastStart, NextDue string
	Stale                           bool
}

const listTime = "2006-01-02T15:04:05Z"

// Describe returns a job's listing from its state at the database time now,
// by the due rule: a job is due unless its latest attempt finished ok and
// started less than one interval ago, or is still running within its lease.
// UR-319 c:b1cf06eb
func Describe(job Job, state *State, now time.Time) Listing {
	if state == nil {
		return Listing{LastOutcome: "-", LastStart: "-", NextDue: "now"}
	}
	listing := Listing{LastStart: state.Started.UTC().Format(listTime), NextDue: "now"}
	switch {
	case state.Finished == nil:
		listing.LastOutcome = "running"
		if state.LeaseEnd.After(now) {
			listing.NextDue = state.LeaseEnd.UTC().Format(listTime)
		} else {
			// UR-319 c:b1cf06eb the lease expired without a finish: stale.
			listing.Stale = true
		}
	case state.Outcome == "ok":
		listing.LastOutcome = "ok"
		if next := state.Started.Add(job.Interval); next.After(now) {
			listing.NextDue = next.UTC().Format(listTime)
		}
	default:
		listing.LastOutcome = "failed:" + state.Category
	}
	return listing
}
