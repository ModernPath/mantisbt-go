package reporting

import (
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func filterSnapshot(search string) func(*FilterSnapshot) (CompatibilityFilter, error) {
	return func(*FilterSnapshot) (CompatibilityFilter, error) {
		return CompatibilityFilter{
			Search:  search,
			Numbers: map[string][]int64{"status": {10}},
		}, nil
	}
}

// SR-329-0: a temporary filter is scoped to the exact authorized session and project.
func TestFilterStateBindingsAndExpiry(t *testing.T) {
	now := time.Unix(1, 0)
	active := true
	state := NewFilterState(func() time.Time { return now }, func(string, string) bool { return active })
	key, err := state.Apply("session", "actor", "project", FilterStateAction{}, filterSnapshot("first"))
	if err != nil {
		t.Fatalf("create filter: %v", err)
	}
	if raw, err := base64.RawURLEncoding.DecodeString(key); err != nil || len(raw) != 32 {
		t.Fatalf("key is not a 32-byte opaque value: %v", err)
	}
	for _, request := range [][3]string{
		{"other", "actor", "project"}, {"session", "other", "project"}, {"session", "actor", "other"},
	} {
		if _, err := state.Resolve(request[0], request[1], request[2], key); !errors.Is(err, ErrFilterUnavailable) {
			t.Fatalf("cross-binding key resolved: %v", err)
		}
	}
	now = now.Add(29 * time.Minute)
	got, err := state.Resolve("session", "actor", "project", key)
	if err != nil || got.Filter.Search != "first" {
		t.Fatalf("reloaded filter = %#v, %v", got, err)
	}
	got.Filter.Numbers["status"][0] = 90
	stored, err := state.Resolve("session", "actor", "project", key)
	if err != nil || stored.Filter.Numbers["status"][0] != 10 {
		t.Fatalf("resolved clone mutated server state: %#v, %v", stored, err)
	}
	// Keep another key alive so expiry must be enforced per entry.
	companion, err := state.Apply("session", "actor", "project", FilterStateAction{}, filterSnapshot("companion"))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := state.Resolve("session", "actor", "project", companion); err != nil {
		t.Fatalf("later key expired with an earlier key: %v", err)
	}
	if _, err := state.Resolve("session", "actor", "project", key); !errors.Is(err, ErrFilterUnavailable) {
		t.Fatalf("read-only access extended expiration: %v", err)
	}

	key, err = state.Apply("session", "actor", "project", FilterStateAction{}, filterSnapshot("second"))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(29 * time.Minute)
	gotKey, err := state.Apply("session", "actor", "project", FilterStateAction{SourceKey: key}, filterSnapshot("renewed"))
	if err != nil || gotKey != key {
		t.Fatalf("temporary update did not reuse its key: %q, %v", gotKey, err)
	}
	now = now.Add(time.Minute)
	if got, err := state.Resolve("session", "actor", "project", key); err != nil || got.Filter.Search != "renewed" {
		t.Fatalf("successful update did not renew expiration: %#v, %v", got, err)
	}
	active = false
	state.Revoke("session")
	if _, err := state.Resolve("session", "actor", "project", key); !errors.Is(err, ErrFilterUnavailable) {
		t.Fatalf("revoked session still has filter state: %v", err)
	}
	if _, err := state.Apply("session", "actor", "project", FilterStateAction{}, filterSnapshot("denied")); !errors.Is(err, ErrFilterUnavailable) {
		t.Fatalf("revoked session allocated a filter: %v", err)
	}
}

// SR-329-0: check capacity before calling any callback that can write a working filter.
func TestFilterStateCapacityAndFailedCommit(t *testing.T) {
	now := time.Unix(1, 0)
	state := NewFilterState(func() time.Time { return now }, func(string, string) bool { return true })
	const session = "session"
	first, err := state.Apply(session, "actor", "0", FilterStateAction{}, filterSnapshot("original"))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var wg sync.WaitGroup
	results := make(chan error, 47)
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := state.Apply(session, "actor", fmt.Sprint(i%2), FilterStateAction{}, func(*FilterSnapshot) (CompatibilityFilter, error) {
				calls.Add(1)
				return CompatibilityFilter{Search: "original"}, nil
			})
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	successes := 1
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrFilterLimit):
		default:
			t.Fatalf("concurrent allocation failed for a different reason: %v", err)
		}
	}
	if successes != 32 || calls.Load() != 31 {
		t.Fatalf("counts at capacity: %d allocated, %d additional writes", successes, calls.Load())
	}
	if _, err := state.Apply(session, "actor", "0", FilterStateAction{SourceKey: first, ForceNew: true}, func(*FilterSnapshot) (CompatibilityFilter, error) {
		t.Fatal("at-capacity fork invoked the persistent callback")
		return CompatibilityFilter{}, nil
	}); !errors.Is(err, ErrFilterLimit) {
		t.Fatalf("at-capacity temporary fork error: %v", err)
	}
	writeFailure := errors.New("fixture write failure")
	if _, err := state.Apply(session, "actor", "0", FilterStateAction{SourceKey: first}, func(source *FilterSnapshot) (CompatibilityFilter, error) {
		source.Filter.Search = "must not survive"
		return source.Filter, writeFailure
	}); !errors.Is(err, writeFailure) {
		t.Fatalf("failed callback error: %v", err)
	}
	before, err := state.Resolve(session, "actor", "0", first)
	if err != nil || before.Filter.Search != "original" {
		t.Fatalf("failed callback modified a key: %#v, %v", before, err)
	}
	if got, err := state.Apply(session, "actor", "0", FilterStateAction{SourceKey: first}, filterSnapshot("allowed update")); err != nil || got != first {
		t.Fatalf("existing key could not update at capacity: %q, %v", got, err)
	}
	now = now.Add(30 * time.Minute)
	if _, err := state.Apply(session, "actor", "0", FilterStateAction{}, filterSnapshot("reclaimed")); err != nil {
		t.Fatalf("expired keys not reclaimed: %v", err)
	}
}

// SR-329-0: persistent source snapshots survive equivalent temporary or persistent actions.
func TestFilterStateKeepsPersistentSnapshotsAndUnkeyedSummary(t *testing.T) {
	state := NewFilterState(nil, func(string, string) bool { return true })
	committed, err := state.Apply("session", "actor", "", FilterStateAction{Persistent: true}, filterSnapshot("committed"))
	if err != nil {
		t.Fatal(err)
	}
	fork, err := state.Apply("session", "actor", "", FilterStateAction{SourceKey: committed}, filterSnapshot("fork"))
	if err != nil || fork == committed || fork == "" {
		t.Fatalf("persistent source was not forked: %q, %v", fork, err)
	}
	old, err := state.Resolve("session", "actor", "", committed)
	if err != nil || !old.Persistent || old.Filter.Search != "committed" {
		t.Fatalf("persisted snapshot changed: %#v, %v", old, err)
	}
	if key, err := state.Apply("session", "actor", "", FilterStateAction{SourceKey: fork, Persistent: true, Unkeyed: true}, filterSnapshot("summary")); err != nil || key != "" {
		t.Fatalf("unkeyed summary allocated a slot: %q, %v", key, err)
	}
	got, err := state.Resolve("session", "actor", "", fork)
	if err != nil || got.Persistent || got.Filter.Search != "fork" {
		t.Fatalf("summary changed its source key: %#v, %v", got, err)
	}
}
