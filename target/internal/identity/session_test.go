package identity

import (
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var testVerifier = sync.OnceValues(func() ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte("disposable fixture password"), 12)
})

// SR-323-0 criterion fa164de6-2f66-4ea6-ac3d-46b64aaf1ed5; TestCase b5fda6b2-261c-4e75-bbb8-965b9d9750ee.
func TestSessionLifecycle(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	hash, err := testVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []Account{{ID: "reporter-1", Username: "reporter", Verifier: string(hash), Enabled: true}}
	s, err := New(accounts, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	first, accepted, err := s.Begin("reporter", "disposable fixture password", "")
	if err != nil || !accepted || first == "" {
		t.Fatal("enabled fixture did not establish a session")
	}
	if actor, ok := s.Actor(first); !ok || actor != "reporter-1" {
		t.Fatal("issued session did not resolve to the fixture actor")
	}
	second, accepted, err := s.Begin("reporter", "disposable fixture password", first)
	if err != nil || !accepted || second == first {
		t.Fatal("successful sign-in did not rotate the presented session")
	}
	if _, ok := s.Actor(first); ok {
		t.Fatal("previous session is still valid")
	}
	if _, ok := s.Actor("unissued"); ok {
		t.Fatal("unknown session was recognized")
	}
	restart, err := New(accounts, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := restart.Actor(second); ok {
		t.Fatal("restart retained a session")
	}
	now = now.Add(8*time.Hour - time.Nanosecond)
	if _, ok := s.Actor(second); !ok {
		t.Fatal("session expired before eight hours")
	}
	now = now.Add(time.Nanosecond)
	if _, ok := s.Actor(second); ok {
		t.Fatal("session remained valid at the exact expiration boundary")
	}
}
