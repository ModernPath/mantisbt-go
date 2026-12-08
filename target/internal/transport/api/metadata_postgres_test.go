package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/transport/api"
)

// TestCase 4e54be3b-abf7-402f-98a9-66c3bd162c11
func TestNativeAPIOfflineRefusesBeforeAuthentication(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	f.mount(api.Options{Offline: true})
	before := f.fullSnapshot(t)
	// SR-389 c:34d754e2 offline: every /api/ request, with or without a valid token, is 503 service_offline
	// with no-store and X-Request-Id and without X-Mantis-Version.
	for label, w := range map[string]*httptest.ResponseRecorder{
		"valid token users/me":   f.bearer(http.MethodGet, "/api/v1/users/me", value, ""),
		"valid token create":     f.bearer(http.MethodPost, nativeCreate, value, `{"name":"offline"}`),
		"valid token revoke":     f.bearer(http.MethodDelete, unknownTokenPath, value, ""),
		"valid token unknown":    f.bearer(http.MethodGet, "/api/v1/nope", value, ""),
		"no token":               f.native(http.MethodGet, "/api/v1/users/me", "", "", nil),
		"unknown token":          f.bearer(http.MethodGet, "/api/v1/users/me", strings.Repeat("A", 43), ""),
		"wrong host, offline":    f.native(http.MethodGet, "/api/v1/users/me", "Bearer "+value, "", func(r *http.Request) { r.Host = "attacker.test:8443" }),
		"without TLS, offline":   f.native(http.MethodGet, "/api/v1/users/me", "Bearer "+value, "", func(r *http.Request) { r.TLS = nil }),
		"bare /api path offline": f.bearer(http.MethodGet, "/api", value, ""),
	} {
		expectEnvelope(t, w, http.StatusServiceUnavailable, "service_offline", nil, label)
		expectMetadata(t, w, "", label)
		if got := w.Header().Get("WWW-Authenticate"); got != "" {
			t.Fatalf("%s: WWW-Authenticate %q while offline", label, got)
		}
	}
	// SR-389 c:34d754e2 the token's last-use time is unchanged.
	if f.fullSnapshot(t) != before {
		t.Fatal("an offline request changed a token, including its last use")
	}
	// SR-389 c:34d754e2 offline also without a database (no token service).
	bare := api.New(nil, nil, authority, api.Options{Offline: true})
	r := httptest.NewRequest(http.MethodGet, origin+"/api/v1/users/me", nil)
	r.Header.Set("Authorization", "Bearer "+value)
	w := httptest.NewRecorder()
	api.Mount(f.web, bare).ServeHTTP(w, r)
	expectEnvelope(t, w, http.StatusServiceUnavailable, "service_offline", nil, "offline without a database")
	expectMetadata(t, w, "", "offline without a database")
}

// TestCase f0c08ca4-b3a1-4418-802f-91133990d3b2
func TestNativeAPIDisabledRefusesAfterAuthentication(t *testing.T) {
	f := openTokenFixture(t)
	value, id := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	f.mount(api.Options{Disabled: true})
	before := f.snapshot(t)
	// SR-389 c:7e7f58cb disabled: a request without a valid token is 401 unauthenticated with X-Mantis-Version.
	for label, w := range map[string]*httptest.ResponseRecorder{
		"no token":      f.native(http.MethodGet, "/api/v1/users/me", "", "", nil),
		"unknown token": f.bearer(http.MethodGet, "/api/v1/users/me", strings.Repeat("A", 43), ""),
		"basic scheme":  f.native(http.MethodPost, nativeCreate, "Basic "+value, `{"name":"x"}`, nil),
	} {
		expectEnvelope(t, w, http.StatusUnauthorized, "unauthenticated", nil, label)
		expectMetadata(t, w, defaultVersion, label)
		if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Fatalf("%s: WWW-Authenticate %q; want Bearer", label, got)
		}
	}
	// SR-389 c:7e7f58cb disabled: a request with a valid token is 503 api_disabled with X-Mantis-Version, on every route.
	for label, w := range map[string]*httptest.ResponseRecorder{
		"users/me": f.bearer(http.MethodGet, "/api/v1/users/me", value, ""),
		"create":   f.bearer(http.MethodPost, nativeCreate, value, `{"name":"while disabled"}`),
		"revoke":   f.bearer(http.MethodDelete, nativeCreate+"/"+id, value, ""),
		"unknown":  f.bearer(http.MethodGet, "/api/v1/nope", value, ""),
	} {
		expectEnvelope(t, w, http.StatusServiceUnavailable, "api_disabled", nil, label)
		expectMetadata(t, w, defaultVersion, label)
	}
	if f.snapshot(t) != before {
		t.Fatal("a request to the disabled API created or revoked a token")
	}
	if row, _ := f.row(t, id); row.LastUsedAt == nil {
		t.Fatal("the disabled API refused before authentication; want after (last use recorded)")
	}
}

// TestCase d6b41020-720e-4607-822a-1e32fc843799
func TestNativeAPIResponseHeaders(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1, p2}, allOperations, nil)
	_, revokeID := f.seed(t, ownerID, "to revoke", []string{p1}, allOperations, nil)
	disabled, _ := f.seed(t, disabledID, "disabled owner", []string{p1}, allOperations, nil)
	seen := map[string]string{}
	check := func(label string, w *httptest.ResponseRecorder, version string) {
		t.Helper()
		// SR-389 c:838be91a every /api/ response, success or refusal, carries the legacy Cache-Control,
		// X-Mantis-Version with the configured version and a request ID unique per request.
		id := expectMetadata(t, w, version, label)
		if other, dup := seen[id]; dup {
			t.Fatalf("%s: X-Request-Id %q repeats the one of %s", label, id, other)
		}
		seen[id] = label
	}
	for _, c := range []struct {
		label string
		w     *httptest.ResponseRecorder
		code  int
	}{
		{"users/me 200", f.bearer(http.MethodGet, "/api/v1/users/me", value, ""), http.StatusOK},
		{"users/me again 200", f.bearer(http.MethodGet, "/api/v1/users/me", value, ""), http.StatusOK},
		{"create 201", f.bearer(http.MethodPost, nativeCreate, value, `{"name":"headers"}`), http.StatusCreated},
		{"revoke 204", f.bearer(http.MethodDelete, nativeCreate+"/"+revokeID, value, ""), http.StatusNoContent},
		{"invalid body 400", f.bearer(http.MethodPost, nativeCreate, value, `{`), http.StatusBadRequest},
		{"no token 401", f.native(http.MethodGet, "/api/v1/users/me", "", "", nil), http.StatusUnauthorized},
		{"disabled account 403", f.bearer(http.MethodGet, "/api/v1/users/me", disabled, ""), http.StatusForbidden},
		{"unknown route 404", f.bearer(http.MethodGet, "/api/v1/nope", value, ""), http.StatusNotFound},
		{"wrong method 405", f.bearer(http.MethodPut, "/api/v1/users/me", value, ""), http.StatusMethodNotAllowed},
		{"wrong host 400", f.native(http.MethodGet, "/api/v1/users/me", "Bearer "+value, "", func(r *http.Request) { r.Host = "attacker.test:8443" }), http.StatusBadRequest},
		{"without TLS 400", f.native(http.MethodGet, "/api/v1/users/me", "Bearer "+value, "", func(r *http.Request) { r.TLS = nil }), http.StatusBadRequest},
	} {
		expectStatus(t, c.w, c.code, c.label)
		check(c.label, c.w, defaultVersion) // SR-389 c:838be91a default 2.30.0-dev
	}
	// SR-389 c:838be91a a configured version is the one sent.
	f.mount(api.Options{Version: "2.31.4"})
	check("configured version", f.bearer(http.MethodGet, "/api/v1/users/me", value, ""), "2.31.4")
	check("configured version refusal", f.native(http.MethodGet, "/api/v1/users/me", "", "", nil), "2.31.4")

	// SR-389 c:838be91a browser routes and /readyz gain none of these headers; their Cache-Control stays as today.
	session := f.signIn(t, "owner")
	for _, c := range []struct {
		label  string
		method string
		path   string
		cookie bool
	}{
		{"readyz", http.MethodGet, "/readyz", false},
		{"sign-in page", http.MethodGet, "/", false},
		{"settings page", http.MethodGet, settingsPath, true},
	} {
		send := func(h http.Handler) *httptest.ResponseRecorder {
			r := httptest.NewRequest(c.method, origin+c.path, nil)
			if c.cookie {
				r.AddCookie(&http.Cookie{Name: "__Host-mantis_session", Value: session})
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		mounted, direct := send(f.handler), send(f.web)
		for _, header := range []string{"X-Mantis-Version", "X-Request-Id"} {
			if got, present := mounted.Header()[header]; present {
				t.Fatalf("%s: %s %q on a browser route", c.label, header, got)
			}
		}
		if mounted.Code != direct.Code || mounted.Header().Get("Cache-Control") != direct.Header().Get("Cache-Control") {
			t.Fatalf("%s: %d Cache-Control %q; the browser handler alone answers %d %q", c.label, mounted.Code,
				mounted.Header().Get("Cache-Control"), direct.Code, direct.Header().Get("Cache-Control"))
		}
		if mounted.Header().Get("Cache-Control") == legacyCache {
			t.Fatalf("%s: browser route took the native Cache-Control", c.label)
		}
	}
}
