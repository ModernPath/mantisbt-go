package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

// TestCase d0c370c9-547f-4163-9d95-18371a204400
func TestNativeAPIErrorEnvelopeCodes(t *testing.T) {
	f := openTokenFixture(t)
	expires := f.clock.Now().Add(time.Hour)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1}, []string{"issue-read"}, nil)
	expiring, _ := f.seed(t, ownerID, "expiring", []string{p1}, allOperations, &expires)
	protected, _ := f.seed(t, protectedID, "protected", []string{p1}, allOperations, nil)
	disabled, _ := f.seed(t, disabledID, "disabled", []string{p1}, allOperations, nil)
	before := f.snapshot(t)

	// SR-391 c:e0432922 a request without TLS or with another authority: 400 invalid_request (online, with X-Mantis-Version).
	for label, change := range map[string]func(*http.Request){
		"without TLS":  func(r *http.Request) { r.TLS = nil },
		"foreign host": func(r *http.Request) { r.Host = "attacker.test:8443" },
	} {
		w := f.native(http.MethodPost, nativeCreate, "Bearer "+value, `{"name":"x"}`, change)
		expectEnvelope(t, w, http.StatusBadRequest, "invalid_request", nil, label)
		expectMetadata(t, w, defaultVersion, label)
		if got := w.Header().Get("WWW-Authenticate"); got != "" {
			t.Fatalf("%s: WWW-Authenticate %q on a transport refusal", label, got)
		}
	}
	// SR-391 c:e0432922 token-create body over 16384 bytes, malformed JSON, invalid expires_at and a refused
	// token request: 400 validation_failed without fields.
	for label, body := range map[string]string{
		"body over 16384":    `{"name":"` + strings.Repeat("n", 16384) + `"}`,
		"malformed JSON":     `{"name":`,
		"unknown field":      `{"label":"x"}`,
		"invalid expires_at": `{"name":"x","expires_at":"tomorrow"}`,
		"name too long":      `{"name":"` + strings.Repeat("n", 129) + `"}`,
		"unknown operation":  `{"name":"x","scope":{"operations":["issue-delete"]}}`,
		"invisible project":  fmt.Sprintf(`{"name":"x","scope":{"projects":[%q]}}`, p3),
	} {
		expectEnvelope(t, f.bearer(http.MethodPost, nativeCreate, value, body), http.StatusBadRequest, "validation_failed", nil, label)
	}
	// SR-391 c:e0432922 missing, unknown or expired token: 401 unauthenticated with WWW-Authenticate: Bearer;
	// an expired and an unknown token get the same body.
	unknown := f.bearer(http.MethodDelete, unknownTokenPath, strings.Repeat("B", 43), "")
	f.clock.Set(expires)
	expired := f.bearer(http.MethodDelete, unknownTokenPath, expiring, "")
	for label, w := range map[string]*httptest.ResponseRecorder{
		"missing": f.native(http.MethodPost, nativeCreate, "", `{"name":"x"}`, nil),
		"unknown": unknown,
		"expired": expired,
	} {
		expectEnvelope(t, w, http.StatusUnauthorized, "unauthenticated", nil, label)
		expectUnauthenticated(t, w, label)
	}
	if expired.Body.String() != unknown.Body.String() {
		t.Fatalf("expired body %q differs from unknown body %q", expired.Body.String(), unknown.Body.String())
	}
	// SR-391 c:e0432922 disabled account 403 account_disabled; protected account 403 account_protected.
	expectEnvelope(t, f.bearer(http.MethodPost, nativeCreate, disabled, `{"name":"x"}`), http.StatusForbidden, "account_disabled", nil, "disabled account")
	expectEnvelope(t, f.bearer(http.MethodPost, nativeCreate, protected, `{"name":"x"}`), http.StatusForbidden, "account_protected", nil, "protected create")
	expectEnvelope(t, f.bearer(http.MethodDelete, unknownTokenPath, protected, ""), http.StatusForbidden, "account_protected", nil, "protected revoke")
	// SR-391 c:e0432922 scope refusal: 403 insufficient_scope with WWW-Authenticate: Bearer error="insufficient_scope".
	wider := f.bearer(http.MethodPost, nativeCreate, value, fmt.Sprintf(`{"name":"wider","scope":{"projects":[%q]}}`, p2))
	expectEnvelope(t, wider, http.StatusForbidden, "insufficient_scope", nil, "wider project")
	expectInsufficientScope(t, wider, "wider project")
	// SR-391 c:e0432922 unknown token (a revoke of an unknown or foreign token id): 404 not_found.
	expectEnvelope(t, f.bearer(http.MethodDelete, unknownTokenPath, value, ""), http.StatusNotFound, "not_found", nil, "unknown token id")
	// SR-391 c:e0432922 through Authorize: a project the owner cannot see 404 not_found, scope 403 insufficient_scope.
	principal := identity.Principal{Token: f.token(t, f.rowNamed(t, ownerID, "presenting").ID), Username: "owner"}
	w := httptest.NewRecorder()
	f.api.Authorize(context.Background(), w, principal, identity.OperationIssueRead, p3)
	expectEnvelope(t, w, http.StatusNotFound, "not_found", nil, "invisible project")
	w = httptest.NewRecorder()
	f.api.Authorize(context.Background(), w, principal, identity.OperationIssueReport, p1)
	expectEnvelope(t, w, http.StatusForbidden, "insufficient_scope", nil, "operation outside scope")
	expectInsufficientScope(t, w, "operation outside scope")
	if f.snapshot(t) != before {
		t.Fatal("a refused request changed the stored tokens")
	}
	// SR-391 c:e0432922 token store failure: 503 unavailable.
	f.clock.Set(expires.Add(-30 * time.Minute))
	f.exec(t, "REVOKE SELECT ON "+f.schema+".api_tokens FROM "+f.role)
	for label, w := range map[string]*httptest.ResponseRecorder{
		"store create": f.bearer(http.MethodPost, nativeCreate, value, `{"name":"x"}`),
		"store revoke": f.bearer(http.MethodDelete, unknownTokenPath, value, ""),
	} {
		body := expectEnvelope(t, w, http.StatusServiceUnavailable, "unavailable", nil, label)
		if strings.Contains(body.Message, "api_tokens") || strings.Contains(body.Message, "permission") {
			t.Fatalf("%s: 503 exposed the store error %q", label, body.Message)
		}
	}
	f.exec(t, "GRANT SELECT ON "+f.schema+".api_tokens TO "+f.role)
}

// TestCase 302e908d-1fcd-404b-b4ae-075a171145ca
func TestNativeAPIUnknownRouteAndMethod(t *testing.T) {
	f := openTokenFixture(t)
	value, id := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	// SR-391 c:25bc9e33 an unknown path under /api/v1/ is 404 not_found after authentication, 401 without a token.
	for _, path := range []string{"/api/v1/nope", "/api/v1/users/me/token/" + id + "/extra", "/api/v1/users", "/api", "/api/v1/users/me/", "/api/v1//users/me", "/api/v1/users/../users/me"} {
		expectEnvelope(t, f.bearer(http.MethodGet, path, value, ""), http.StatusNotFound, "not_found", nil, "unknown "+path)
		w := f.native(http.MethodGet, path, "", "", nil)
		expectEnvelope(t, w, http.StatusUnauthorized, "unauthenticated", nil, "no token "+path)
		expectUnauthenticated(t, w, "no token "+path)
	}
	// SR-391 c:25bc9e33 a known path with an unsupported method is 405 method_not_allowed with Allow.
	for _, c := range []struct {
		method, path, allow string
	}{
		{http.MethodGet, nativeCreate, "POST"},
		{http.MethodDelete, nativeCreate, "POST"},
		{http.MethodPost, "/api/v1/users/me", "GET"},
		{http.MethodHead, "/api/v1/users/me", "GET"},
		{http.MethodPut, nativeCreate + "/" + id, "DELETE"},
	} {
		w := f.bearer(c.method, c.path, value, "")
		expectStatus(t, w, http.StatusMethodNotAllowed, c.method+" "+c.path)
		if got := w.Header().Get("Allow"); got != c.allow {
			t.Fatalf("%s %s: Allow %q; want %q", c.method, c.path, got, c.allow)
		}
		if c.method == http.MethodHead {
			continue // net/http sends a HEAD response without its body
		}
		expectEnvelope(t, w, http.StatusMethodNotAllowed, "method_not_allowed", nil, c.method+" "+c.path)
	}
	// SR-391 c:25bc9e33 a pattern registered for several methods lists them in registration order.
	f.api.Handle(http.MethodGet, "/api/v1/probe/{id}", func(w http.ResponseWriter, r *http.Request, p identity.Principal) {
		w.WriteHeader(http.StatusNoContent)
	})
	f.api.Handle(http.MethodHead, "/api/v1/probe/{id}", func(w http.ResponseWriter, r *http.Request, p identity.Principal) {
		w.WriteHeader(http.StatusNoContent)
	})
	expectStatus(t, f.bearer(http.MethodGet, "/api/v1/probe/7", value, ""), http.StatusNoContent, "registered GET")
	w := f.bearer(http.MethodPut, "/api/v1/probe/7", value, "")
	expectEnvelope(t, w, http.StatusMethodNotAllowed, "method_not_allowed", nil, "probe PUT")
	if got := w.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("probe Allow %q; want GET, HEAD", got)
	}
	// Without a token the method check never runs: 401 first.
	expectEnvelope(t, f.native(http.MethodPut, "/api/v1/probe/7", "", "", nil), http.StatusUnauthorized, "unauthenticated", nil, "probe PUT without token")
}
