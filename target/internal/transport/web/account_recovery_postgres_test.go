package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	identitypg "mantisbtmodern.local/pilot/internal/identity/postgres"
)

type memoryNotifier struct {
	notes []identity.RecoveryNotification
}

func (m *memoryNotifier) Notify(_ context.Context, note identity.RecoveryNotification) error {
	m.notes = append(m.notes, note)
	return nil
}

// SR-376-0 criterion 673dbbdd-e2a1-4380-ac16-2efee91c11fe.
func TestAccountRecoveryPostgres(t *testing.T) {
	db := openReportingDB(t)
	for _, mig := range []string{
		"0005_queue_presentation.sql", "0006_filter_compatibility.sql",
		"0007_project_status.sql", "0008_named_views.sql",
		"0009_project_membership_governance.sql", "0010_csv_export_policy.sql",
		"0011_project_metadata_governance.sql", "0012_workflow_policy.sql",
		"0013_scoped_settings.sql", "0014_account_recovery.sql",
	} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON account_recovery_profiles, account_recovery_tokens TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "reporter-1", Username: "rep1", DisplayName: "Reporter One", Verifier: string(hash), Enabled: true},
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	sessions, err := identity.New(accounts, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	store := identitypg.NewRecoveryStore(db.pool)
	if err := store.EnsureProfile(t.Context(), "reporter-1", "rep1@pilot.local"); err != nil {
		t.Fatal(err)
	}
	sessions.AttachVerifierStore(store)
	notifier := &memoryNotifier{}
	recoverySvc := identity.NewRecoveryService(store, notifier, sessions, func() time.Time { return now })

	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachRecovery(recoverySvc)

	// Start an existing session that must be invalidated by password recovery.
	oldTok, ok, err := sessions.Begin("rep1", testPassword, "")
	if err != nil || !ok {
		t.Fatalf("initial Begin failed: %v", err)
	}

	// Uniform acknowledgement for unknown email (no notification dispatched).
	form := url.Values{"action": {"request"}, "email": {"nobody@pilot.local"}}
	req := httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/recovery", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(notifier.notes) != 0 {
		t.Fatalf("expected uniform 200 and 0 notes for unknown email, got %d (%d notes)", rec.Code, len(notifier.notes))
	}

	// Uniform acknowledgement for known email dispatches exactly 1 token.
	form = url.Values{"action": {"request"}, "email": {"REP1@PILOT.LOCAL"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/recovery", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(notifier.notes) != 1 {
		t.Fatalf("expected 200 and 1 note for known email, got %d (%d notes)", rec.Code, len(notifier.notes))
	}
	recoveryToken := notifier.notes[0].Token

	// Consume recovery token to set a new password.
	form = url.Values{"action": {"confirm"}, "token": {recoveryToken}, "new_password": {"recovered-pass-1"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/recovery", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on token consumption, got %d: %s", rec.Code, rec.Body.String())
	}

	// Prior session invalidated.
	if _, stillActive := sessions.Actor(oldTok); stillActive {
		t.Fatal("expected prior session to be invalidated after password recovery")
	}

	// Reusing consumed token is rejected with 403 and zero credential mutation.
	form = url.Values{"action": {"confirm"}, "token": {recoveryToken}, "new_password": {"hijack-pass-2"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/recovery", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on reused token, got %d", rec.Code)
	}

	// Sign-in works with recovered password and fails with old password.
	if _, ok, _ := sessions.Begin("rep1", testPassword, ""); ok {
		t.Fatal("expected old password to be rejected after recovery")
	}
	newTok, ok, _ := sessions.Begin("rep1", "recovered-pass-1", "")
	if !ok {
		t.Fatal("expected recovered password to succeed on sign-in")
	}

	// GET /workspace/account/password renders form_token and current email.
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/password", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: newTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "rep1@pilot.local") {
		t.Fatalf("expected 200 with email on /workspace/account/password, got %d", rec.Code)
	}
	m := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing form_token in /workspace/account/password")
	}

	// Wrong current password rejected with 403.
	form = url.Values{
		"form_token":       {m[1]},
		"action":           {"email"},
		"current_password": {"wrong-pass"},
		"new_email":        {"updated@pilot.local"},
	}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/password", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: newTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong current password, got %d", rec.Code)
	}

	m = regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing rotated form_token")
	}

	// Valid current password sets pending_email and dispatches email-change token.
	form = url.Values{
		"form_token":       {m[1]},
		"action":           {"email"},
		"current_password": {"recovered-pass-1"},
		"new_email":        {"updated@pilot.local"},
	}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/password", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: newTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "updated@pilot.local") {
		t.Fatalf("expected 200 with pending email, got %d: %s", rec.Code, rec.Body.String())
	}
}
