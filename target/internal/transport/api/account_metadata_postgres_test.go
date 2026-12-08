package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/transport/api"
)

const nativeExpectedCacheControl = "no-store, no-cache, must-revalidate, max-age=0"

func nativeTLSRead(t *testing.T, server *httptest.Server, path, token string) (int, http.Header, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = authority
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(body)
}

func assertNativeTLSMetadata(t *testing.T, headers http.Header, body, version string) string {
	t.Helper()
	id := headers.Get("X-Request-Id")
	if headers.Get("Cache-Control") != nativeExpectedCacheControl || headers.Get("X-Mantis-Version") != version || id == "" || strings.Contains(body, id) {
		t.Fatalf("native metadata = %v, version %q, body %s", headers, version, body)
	}
	return id
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIServiceMetadataFlow,
// TestUsersMeProjection, TestUsersMeDisabledAccount.
func TestNativeAccountAndMetadataPostgres(t *testing.T) {
	f := openTokenFixture(t)
	expires := f.clock.Now().Add(time.Hour)
	value, id := f.seed(t, ownerID, "presenting fixture", []string{p1}, []string{"issue-report"}, &expires)
	other, _ := f.seed(t, ownerID, "private second token", []string{p2}, allOperations, nil)
	disabled, _ := f.seed(t, disabledID, "disabled fixture", []string{p1}, allOperations, nil)
	server := httptest.NewTLSServer(api.Mount(f.handler, api.New(f.tokens, f.scope, authority, api.Options{Profiles: f.sessions, Version: "review-967"})))
	t.Cleanup(server.Close)
	status, headers, body := nativeTLSRead(t, server, "/api/v1/users/me", value)
	first := assertNativeTLSMetadata(t, headers, body, "review-967")
	var account any
	if status != 200 || json.Unmarshal([]byte(body), &account) != nil {
		t.Fatalf("account response HTTP %d %q", status, body)
	}
	want := map[string]any{
		"id": ownerID, "username": "owner", "display_name": "Token Owner",
		"token": map[string]any{"id": id, "name": "presenting fixture", "expires_at": expires.Format(time.RFC3339),
			"scope": map[string]any{"projects": []any{p1}, "operations": []any{"issue-report"}}},
	}
	if !reflect.DeepEqual(account, want) || strings.Contains(body, value) || strings.Contains(body, other) {
		t.Fatalf("account leaked internal data or changed its public projection: %s", body)
	}
	status, headers, body = nativeTLSRead(t, server, "/api/v1/nope", value)
	second := assertNativeTLSMetadata(t, headers, body, "review-967")
	if first == second || status != 404 || body != "{\"code\":\"not_found\",\"message\":\"Not found.\"}\n" {
		t.Fatalf("unknown route response HTTP %d headers %v body %s", status, headers, body)
	}
	status, headers, body = nativeTLSRead(t, server, "/api/v1/users/me", disabled)
	assertNativeTLSMetadata(t, headers, body, "review-967")
	if status != 403 || body != "{\"code\":\"account_disabled\",\"message\":\"Access denied.\"}\n" {
		t.Fatalf("disabled account response HTTP %d %s", status, body)
	}
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIOfflineAndDisabledFlow,
// TestNativeAPIOfflineRefusesBeforeAuthentication, TestNativeAPIDisabledRefusesAfterAuthentication.
func TestNativeAvailabilityModesPostgres(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting fixture", []string{p1}, allOperations, nil)
	baseline := httptest.NewTLSServer(f.handler)
	t.Cleanup(baseline.Close)
	readyStatus, readyHeaders, readyBody := nativeTLSRead(t, baseline, "/readyz", "")
	before := f.fullSnapshot(t)
	offline := httptest.NewTLSServer(api.Mount(f.handler, api.New(f.tokens, f.scope, authority, api.Options{Profiles: f.sessions, Offline: true})))
	t.Cleanup(offline.Close)
	for _, presented := range []string{"", value} {
		status, headers, body := nativeTLSRead(t, offline, "/api/v1/users/me", presented)
		assertNativeTLSMetadata(t, headers, body, "")
		if status != 503 || body != "{\"code\":\"service_offline\",\"message\":\"Mantis Offline\"}\n" || f.fullSnapshot(t) != before {
			t.Fatalf("offline response HTTP %d %s or token was used", status, body)
		}
	}
	disabled := httptest.NewTLSServer(api.Mount(f.handler, api.New(f.tokens, f.scope, authority, api.Options{Profiles: f.sessions, Disabled: true})))
	t.Cleanup(disabled.Close)
	status, headers, body := nativeTLSRead(t, disabled, "/api/v1/users/me", "")
	assertNativeTLSMetadata(t, headers, body, "2.30.0-dev")
	if status != 401 || headers.Get("WWW-Authenticate") != "Bearer" || !strings.Contains(body, `"code":"unauthenticated"`) {
		t.Fatalf("unauthenticated disabled API request HTTP %d %v %s", status, headers, body)
	}
	status, headers, body = nativeTLSRead(t, disabled, "/api/v1/users/me", value)
	assertNativeTLSMetadata(t, headers, body, "2.30.0-dev")
	if status != 503 || body != "{\"code\":\"api_disabled\",\"message\":\"API disabled.\"}\n" || f.fullSnapshot(t) == before {
		t.Fatalf("disabled response HTTP %d %s or token was not authenticated", status, body)
	}
	for _, server := range []*httptest.Server{offline, disabled} {
		status, headers, body := nativeTLSRead(t, server, "/readyz", "")
		if status != readyStatus || body != readyBody || headers.Get("Cache-Control") != readyHeaders.Get("Cache-Control") ||
			headers.Get("X-Mantis-Version") != "" || headers.Get("X-Request-Id") != "" {
			t.Fatalf("native availability changed readiness: HTTP %d %s %v", status, body, headers)
		}
	}
}
