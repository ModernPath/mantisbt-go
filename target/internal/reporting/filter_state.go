package reporting

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

const (
	filterStateLimit = 32
	filterStateTTL   = 30 * time.Minute
)

var ErrFilterLimit = errors.New("temporary filter limit reached")

type FilterSnapshot struct {
	Filter     CompatibilityFilter
	Persistent bool
}

type FilterStateAction struct {
	SourceKey  string
	ForceNew   bool
	Persistent bool
	Unkeyed    bool
}

type filterEntry struct {
	snapshot FilterSnapshot
	scope    string
	expires  time.Time
}

type filterSession struct {
	mu          sync.Mutex
	closed      atomic.Bool
	actor       string
	entries     map[string]filterEntry
	retainUntil time.Time
	users       int // guarded by FilterState.mu
}

// FilterState holds the SR-329-0 keyed browser views for verified sessions.
// Keys and their snapshots are never persisted or shared across sessions.
type FilterState struct {
	now      func() time.Time
	active   func(session, actor string) bool
	mu       sync.Mutex
	sessions map[[sha256.Size]byte]*filterSession
}

func NewFilterState(now func() time.Time, active func(session, actor string) bool) *FilterState {
	if now == nil {
		now = time.Now
	}
	return &FilterState{
		now: now, active: active,
		sessions: make(map[[sha256.Size]byte]*filterSession),
	}
}

func (s *FilterState) Resolve(session, actor, scope, key string) (FilterSnapshot, error) {
	state, err := s.acquire(session, actor, false)
	if err != nil {
		return FilterSnapshot{}, err
	}
	defer s.release(state)
	entry, ok := state.entries[key]
	if !ok || entry.scope != scope || !s.now().Before(entry.expires) {
		return FilterSnapshot{}, ErrFilterUnavailable
	}
	snapshot := entry.snapshot
	snapshot.Filter = snapshot.Filter.Clone()
	return snapshot, nil
}

// Apply serializes actions for each session. It checks the source and capacity
// before commit runs and only publishes a snapshot after commit succeeds.
func (s *FilterState) Apply(session, actor, scope string, action FilterStateAction, commit func(source *FilterSnapshot) (CompatibilityFilter, error)) (string, error) {
	state, err := s.acquire(session, actor, true)
	if err != nil {
		return "", err
	}
	defer s.release(state)
	now := s.now()
	for key, entry := range state.entries {
		if !now.Before(entry.expires) {
			delete(state.entries, key)
		}
	}

	var source *FilterSnapshot
	if action.SourceKey != "" {
		entry, ok := state.entries[action.SourceKey]
		if !ok || entry.scope != scope {
			return "", ErrFilterUnavailable
		}
		snapshot := entry.snapshot
		snapshot.Filter = snapshot.Filter.Clone()
		source = &snapshot
	}

	var key string
	if !action.Unkeyed {
		reuse := source != nil && !source.Persistent && !action.Persistent && !action.ForceNew
		if reuse {
			key = action.SourceKey
		} else {
			if len(state.entries) >= filterStateLimit {
				return "", ErrFilterLimit
			}
			key, err = newFilterKey(state.entries)
			if err != nil {
				return "", err
			}
		}
	}

	filter, err := commit(source)
	if err != nil {
		return "", err
	}
	if key != "" && !state.closed.Load() {
		expires := s.now().Add(filterStateTTL)
		state.entries[key] = filterEntry{
			snapshot: FilterSnapshot{Filter: filter.Clone(), Persistent: action.Persistent},
			scope:    scope,
			expires:  expires,
		}
		if expires.After(state.retainUntil) {
			state.retainUntil = expires
		}
	}
	return key, nil
}

func newFilterKey(entries map[string]filterEntry) (string, error) {
	for {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return "", err
		}
		key := base64.RawURLEncoding.EncodeToString(secret[:])
		if _, exists := entries[key]; !exists {
			return key, nil
		}
	}
}

// Revoke drops stored keys when Identity ends or rotates the session.
func (s *FilterState) Revoke(session string) {
	s.RevokeDigest(sha256.Sum256([]byte(session)))
}

func (s *FilterState) RevokeDigest(digest [sha256.Size]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state := s.sessions[digest]; state != nil {
		state.closed.Store(true)
		delete(s.sessions, digest)
	}
}

func (s *FilterState) acquire(session, actor string, create bool) (*filterSession, error) {
	if session == "" || actor == "" || s.active == nil || !s.active(session, actor) {
		return nil, ErrFilterUnavailable
	}
	digest := sha256.Sum256([]byte(session))
	now := s.now()
	s.mu.Lock()
	for key, candidate := range s.sessions {
		if candidate.users == 0 && !now.Before(candidate.retainUntil) {
			delete(s.sessions, key)
		}
	}
	state := s.sessions[digest]
	if state == nil && create {
		state = &filterSession{actor: actor, entries: make(map[string]filterEntry)}
		s.sessions[digest] = state
	}
	if state == nil || state.actor != actor {
		s.mu.Unlock()
		return nil, ErrFilterUnavailable
	}
	state.users++
	s.mu.Unlock()

	state.mu.Lock()
	if state.closed.Load() || !s.active(session, actor) {
		s.release(state)
		return nil, ErrFilterUnavailable
	}
	return state, nil
}

func (s *FilterState) release(state *filterSession) {
	state.mu.Unlock()
	s.mu.Lock()
	state.users--
	s.mu.Unlock()
}
