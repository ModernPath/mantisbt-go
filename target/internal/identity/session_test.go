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

// SR-341-0 criterion cd1527d0-cb28-4ebc-a684-d8f7b57ba638; TestCase a062e293-2c7e-4207-955a-addf2b9856b1.
func TestRecentProofEndsWithSession(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	hash, err := testVerifier()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New([]Account{{ID: "bad-role", Username: "bad", Verifier: string(hash), Enabled: true, SiteRole: "superadmin"}}, nil); err == nil {
		t.Fatal("expected unknown site_role to fail startup")
	}
	if _, err := New([]Account{{ID: "disabled-role", Username: "dis", Verifier: string(hash), Enabled: false, SiteRole: SiteRoleAdministrator}}, nil); err == nil {
		t.Fatal("expected disabled account with site_role to fail startup")
	}
	accounts := []Account{{ID: "admin-1", Username: "admin", Verifier: string(hash), Enabled: true, SiteRole: SiteRoleAdministrator}}
	s, err := New(accounts, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	tok, accepted, err := s.Begin("admin", "disposable fixture password", "")
	if err != nil || !accepted {
		t.Fatal("expected session to start")
	}
	if s.HasRecentProof(tok) {
		t.Fatal("fresh session should not have recent proof")
	}
	if s.ConfirmRecentProof(tok, "wrong password") {
		t.Fatal("wrong password should not grant recent proof")
	}
	if !s.ConfirmRecentProof(tok, "disposable fixture password") {
		t.Fatal("correct password should grant recent proof")
	}
	// GET-style checks at 4m59s must not refresh the fixed 5-minute expiry.
	now = now.Add(4*time.Minute + 59*time.Second)
	if !s.HasRecentProof(tok) {
		t.Fatal("proof should still be valid before 5 minutes")
	}
	now = now.Add(time.Minute)
	if s.HasRecentProof(tok) {
		t.Fatal("proof should expire at 5 minutes without sliding refresh")
	}
	// Re-confirm, then verify sign-out and rotation remove proof.
	if !s.ConfirmRecentProof(tok, "disposable fixture password") {
		t.Fatal("re-confirmation failed")
	}
	rotated, accepted, err := s.Begin("admin", "disposable fixture password", tok)
	if err != nil || !accepted || s.HasRecentProof(tok) || s.HasRecentProof(rotated) {
		t.Fatal("session rotation must clear prior proof and not carry proof to rotated session")
	}
	if !s.ConfirmRecentProof(rotated, "disposable fixture password") {
		t.Fatal("confirmation on rotated session failed")
	}
	s.End(rotated)
	if s.HasRecentProof(rotated) {
		t.Fatal("sign-out must remove recent proof")
	}
}
