package identity

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const sessionLifetime = 8 * time.Hour

// Account is an enabled or disabled synthetic pilot identity.
type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Verifier    string `json:"bcrypt"`
	Enabled     bool   `json:"enabled"`
	// Protected accounts may not manage API tokens (SR-351-0 c:4cba73fc, SR-350-0 c:a02d36c7).
	Protected bool `json:"protected,omitempty"`
	// AccessLevel is the optional global access level of the pilot account
	// file. It stays raw so that an explicit null is told from an absent field.
	AccessLevel json.RawMessage `json:"access_level,omitempty"`
}

type session struct {
	actorID string
	expires time.Time
}

// Service owns the in-process pilot session and the disposable account registry.
type Service struct {
	accounts   map[string]Account
	byUsername map[string]Account
	now        func() time.Time
	dummy      []byte
	mu         sync.Mutex
	sessions   map[[sha256.Size]byte]session
	ended      []func(SessionBinding)
}

var dummyVerifier = sync.OnceValues(func() ([]byte, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	return bcrypt.GenerateFromPassword(secret[:], 12)
})

func New(accounts []Account, now func() time.Time) (*Service, error) {
	dummy, err := dummyVerifier()
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	s := &Service{
		accounts: make(map[string]Account, len(accounts)), byUsername: make(map[string]Account, len(accounts)),
		now: now, dummy: dummy, sessions: make(map[[sha256.Size]byte]session),
	}
	for _, account := range accounts {
		cost, err := bcrypt.Cost([]byte(account.Verifier))
		if err != nil || cost != 12 || strings.TrimSpace(account.ID) == "" || strings.TrimSpace(account.Username) == "" ||
			!validAccessLevel(account.AccessLevel) {
			return nil, errors.New("invalid pilot account configuration")
		}
		if _, exists := s.accounts[account.ID]; exists {
			return nil, errors.New("duplicate pilot account ID")
		}
		if _, exists := s.byUsername[account.Username]; exists {
			return nil, errors.New("duplicate pilot username")
		}
		s.accounts[account.ID] = account
		s.byUsername[account.Username] = account
	}
	return s, nil
}

// Begin verifies a pilot account and atomically rotates the presented session.
// SR-323-0
func (s *Service) Begin(username, password, previous string) (string, bool, error) {
	account, exists := s.byUsername[username]
	verifier := s.dummy
	if exists {
		verifier = []byte(account.Verifier)
	}
	if len(password) == 0 || len(password) > 72 {
		return "", false, nil
	}
	matches := bcrypt.CompareHashAndPassword(verifier, []byte(password)) == nil
	if !exists || !account.Enabled || !matches {
		return "", false, nil
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", false, err
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, existing := range s.sessions {
		if !now.Before(existing.expires) {
			s.removeLocked(key)
		}
	}
	s.endLocked(previous)
	s.sessions[sha256.Sum256([]byte(token))] = session{actorID: account.ID, expires: now.Add(sessionLifetime)}
	return token, true, nil
}

func (s *Service) Actor(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.sessions[key]
	if !exists {
		return "", false
	}
	if !s.now().Before(entry.expires) {
		s.removeLocked(key)
		return "", false
	}
	return entry.actorID, true
}

func (s *Service) End(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.endLocked(token)
}

func (s *Service) endLocked(token string) {
	if token != "" {
		s.removeLocked(sha256.Sum256([]byte(token)))
	}
}

// SessionBinding identifies one live session for transient application state.
type SessionBinding struct {
	digest [sha256.Size]byte
}

// WithSession runs a bounded application-state operation while the session is
// live. The callback must not call back into Identity.
func (s *Service) WithSession(token string, action func(SessionBinding, time.Time, time.Time)) bool {
	if token == "" {
		return false
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.sessions[key]
	if !exists {
		return false
	}
	now := s.now()
	if !now.Before(entry.expires) {
		s.removeLocked(key)
		return false
	}
	action(SessionBinding{key}, now, entry.expires)
	return true
}

// OnSessionEnd registers teardown work for transient application state.
// Callbacks run during session invalidation and must not call back into Identity.
func (s *Service) OnSessionEnd(action func(SessionBinding)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = append(s.ended, action)
}

func (s *Service) removeLocked(key [sha256.Size]byte) {
	if _, exists := s.sessions[key]; !exists {
		return
	}
	delete(s.sessions, key)
	for _, action := range s.ended {
		action(SessionBinding{key})
	}
}
