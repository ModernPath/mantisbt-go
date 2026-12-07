package web

import (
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

// SR-377-0 criteria 769c25de-a096-4619-ab1f-ae70b300511c, c094f478-3a4e-4748-a7e7-eec342589bd2, and e1cf68ad-6047-443d-b0d6-aab544a3fa6b.
func TestAccountPreferencesPostgres(t *testing.T) {
	db := openReportingDB(t)
	for _, mig := range []string{
		"0005_queue_presentation.sql", "0006_filter_compatibility.sql",
		"0014_project_status.sql", "0015_named_views.sql",
		"0016_project_membership_governance.sql", "0017_csv_export_policy.sql",
		"0018_project_metadata_governance.sql", "0019_workflow_policy.sql",
		"0020_scoped_settings.sql", "0021_account_recovery.sql", "0022_account_preferences.sql",
	} {
		sqlBytes, err := os.ReadFile("../../../migrations/" + mig)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(sqlBytes))
	}
	db.exec(t, "GRANT SELECT, INSERT, UPDATE, DELETE ON actor_preferences TO "+db.role)

	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts := []identity.Account{
		{ID: "actor-a", Username: "alice", DisplayName: "Alice", Verifier: string(hash), Enabled: true},
		{ID: "actor-b", Username: "bob", DisplayName: "Bob", Verifier: string(hash), Enabled: true},
	}
	sessions, err := identity.New(accounts, func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	srv := New(sessions, testAuthority, testOrigin)
	srv.AttachPreferences(identity.NewPreferenceService(identitypg.NewPreferenceStore(db.pool), nil))

	aliceTok, ok, _ := sessions.Begin("alice", testPassword, "")
	if !ok {
		t.Fatal("alice login failed")
	}
	bobTok, ok, _ := sessions.Begin("bob", testPassword, "")
	if !ok {
		t.Fatal("bob login failed")
	}

	// GET /workspace/account/preferences renders defaults (UTC, english, 2) and form_token.
	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/preferences", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="2"`) {
		t.Fatalf("expected 200 with default redirect_delay=2, got %d", rec.Code)
	}
	m := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing form_token in /workspace/account/preferences")
	}
	token := m[1]

	// Bad Origin rejected with 403.
	form := url.Values{"form_token": {token}, "action": {"save"}, "timezone": {"Europe/Helsinki"}, "language": {"finnish"}, "redirect_delay": {"10"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Origin, got %d", rec.Code)
	}

	// Bad form_token rejected with 403.
	form.Set("form_token", "invalid-token")
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad form_token, got %d", rec.Code)
	}

	// Valid save persists actor-scoped preferences.
	form.Set("form_token", token)
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/preferences", strings.NewReader(form.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="10"`) {
		t.Fatalf("expected 200 with saved redirect_delay=10, got %d", rec.Code)
	}
	token = regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())[1]

	// Invalid redirect_delay (>30) rejected with 422 without mutating stored preferences.
	invalidForm := url.Values{"form_token": {token}, "action": {"save"}, "timezone": {"Europe/Helsinki"}, "language": {"finnish"}, "redirect_delay": {"31"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/preferences", strings.NewReader(invalidForm.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `value="10"`) {
		t.Fatalf("expected 422 preserving redirect_delay=10, got %d", rec.Code)
	}
	token = regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(rec.Body.String())[1]

	// Bob still has defaults (actor_id isolation).
	req = httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/account/preferences", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: bobTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="2"`) {
		t.Fatalf("expected bob to have default redirect_delay=2, got %d", rec.Code)
	}

	// Reset deletes only Alice's row so defaults apply again.
	resetForm := url.Values{"form_token": {token}, "action": {"reset"}}
	req = httptest.NewRequest(http.MethodPost, "https://"+testAuthority+"/workspace/account/preferences", strings.NewReader(resetForm.Encode()))
	req.Header.Set("Origin", testOrigin)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: aliceTok})
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `value="2"`) {
		t.Fatalf("expected 200 with reset default redirect_delay=2, got %d", rec.Code)
	}
}
