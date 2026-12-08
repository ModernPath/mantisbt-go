package identity

import (
	"context"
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

const (
	sessionLifetime     = 8 * time.Hour
	recentProofLifetime = 5 * time.Minute
)

const (
	// SiteRoleManager grants synthetic site-wide project management on public projects when no local role overrides it.
	SiteRoleManager = "site_manager"
	// SiteRoleAdministrator grants synthetic site-wide project administration, including private projects.
	SiteRoleAdministrator = "site_administrator"
)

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
	SiteRole    string          `json:"site_role,omitempty"`
}

type session struct {
	actorID string
	expires time.Time
}

// Service owns the in-process pilot session and the disposable account registry.
type Service struct {
	accounts      map[string]Account
	byUsername    map[string]Account
	verifierStore VerifierStore
	now           func() time.Time
	dummy         []byte
	mu            sync.Mutex
	sessions      map[[sha256.Size]byte]session
	proofs        map[[sha256.Size]byte]time.Time
	ended         []func(SessionBinding)
}

// AttachVerifierStore wires a durable verifier overlay consulted by Begin and ConfirmRecentProof.
// SR-376-0
func (s *Service) AttachVerifierStore(store VerifierStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.verifierStore = store
}

// InvalidateActorSessions ends active sessions for actorID, optionally preserving exceptToken.
// SR-376-0
func (s *Service) InvalidateActorSessions(actorID, exceptToken string) {
	var exceptKey [sha256.Size]byte
	hasExcept := exceptToken != ""
	if hasExcept {
		exceptKey = sha256.Sum256([]byte(exceptToken))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, entry := range s.sessions {
		if entry.actorID != actorID {
			continue
		}
		if hasExcept && key == exceptKey {
			continue
		}
		s.removeLocked(key)
	}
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
		proofs: make(map[[sha256.Size]byte]time.Time),
	}
	for _, account := range accounts {
		cost, err := bcrypt.Cost([]byte(account.Verifier))
		if err != nil || cost != 12 || strings.TrimSpace(account.ID) == "" || strings.TrimSpace(account.Username) == "" ||
			!validAccessLevel(account.AccessLevel) {
			return nil, errors.New("invalid pilot account configuration")
		}
		switch account.SiteRole {
		case "", SiteRoleManager, SiteRoleAdministrator:
		default:
			return nil, errors.New("invalid pilot site role")
		}
		if !account.Enabled && account.SiteRole != "" {
			return nil, errors.New("disabled pilot account cannot hold a site role")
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
		s.mu.Lock()
		vs := s.verifierStore
		s.mu.Unlock()
		if vs != nil {
			if override, ok, err := vs.LookupVerifier(context.Background(), account.ID); err == nil && ok {
				verifier = []byte(override)
			}
		}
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

// SiteRole returns the synthetic site role for an enabled account.
// SR-341-0
func (s *Service) SiteRole(actorID string) (string, bool) {
	account, exists := s.accounts[actorID]
	if !exists || !account.Enabled {
		return "", false
	}
	return account.SiteRole, true
}

// ConfirmRecentProof verifies the current session actor's password and records
// a fixed five-minute recent proof bound to that session.
// SR-341-0
func (s *Service) ConfirmRecentProof(token, password string) bool {
	if token == "" || len(password) == 0 || len(password) > 72 {
		return false
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	entry, exists := s.sessions[key]
	if !exists {
		s.mu.Unlock()
		return false
	}
	now := s.now()
	if !now.Before(entry.expires) {
		s.removeLocked(key)
		s.mu.Unlock()
		return false
	}
	s.mu.Unlock()

	account, ok := s.accounts[entry.actorID]
	if !ok || !account.Enabled {
		return false
	}
	verifier := []byte(account.Verifier)
	s.mu.Lock()
	vs := s.verifierStore
	s.mu.Unlock()
	if vs != nil {
		if override, found, err := vs.LookupVerifier(context.Background(), entry.actorID); err == nil && found {
			verifier = []byte(override)
		}
	}
	if bcrypt.CompareHashAndPassword(verifier, []byte(password)) != nil {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	current, stillExists := s.sessions[key]
	if !stillExists || current.actorID != entry.actorID || !s.now().Before(current.expires) {
		return false
	}
	s.proofs[key] = s.now().Add(recentProofLifetime)
	return true
}

// HasRecentProof reports whether the session holds an unexpired recent confirmation.
// GET checks never extend the fixed five-minute expiry.
// SR-341-0
func (s *Service) HasRecentProof(token string) bool {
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
	expiry, proved := s.proofs[key]
	if !proved || !now.Before(expiry) {
		delete(s.proofs, key)
		return false
	}
	return true
}

func (s *Service) removeLocked(key [sha256.Size]byte) {
	if _, exists := s.sessions[key]; !exists {
		return
	}
	delete(s.sessions, key)
	delete(s.proofs, key)
	for _, action := range s.ended {
		action(SessionBinding{key})
	}
}
