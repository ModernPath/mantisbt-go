package api_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

const unknownTokenPath = nativeCreate + "/c0000000-0000-4000-8000-00000000000c"

func expectUnauthenticated(t *testing.T, w *httptest.ResponseRecorder, label string) {
	t.Helper()
	expectStatus(t, w, http.StatusUnauthorized, label)
	if got := w.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("%s: WWW-Authenticate %q; want Bearer", label, got)
	}
}

// TestCase 291f45ca-7e00-4541-87ab-e54647643618
func TestNativeAuthenticationAcceptsOnlyBearer(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	session := f.signIn(t, "owner")
	before := f.fullSnapshot(t)
	// SR-348-0 c:c2d28d16 a missing header, another scheme, the bare value and a session cookie alone get 401 Bearer and change nothing.
	for label, change := range map[string]func(*http.Request){
		"missing header": nil,
		"basic scheme":   func(r *http.Request) { r.Header.Set("Authorization", "Basic "+value) },
		"bare value":     func(r *http.Request) { r.Header.Set("Authorization", value) },
		"empty bearer":   func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
		"two headers": func(r *http.Request) {
			r.Header.Add("Authorization", "Bearer "+value)
			r.Header.Add("Authorization", "Bearer "+value)
		},
		"session cookie only": func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "__Host-mantis_session", Value: session})
		},
		"token as cookie": func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "api_token", Value: value}) },
	} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			path := nativeCreate
			if method == http.MethodDelete {
				path = unknownTokenPath
			}
			expectUnauthenticated(t, f.native(method, path, "", `{"name":"refused"}`, change), label)
		}
	}
	if f.fullSnapshot(t) != before {
		t.Fatal("an unauthenticated request changed a token")
	}
	// SR-348-0 c:c2d28d16 a request with Authorization: Bearer <value> is handled as the token's account.
	for _, scheme := range []string{"Bearer ", "bearer "} {
		created := decodeCreated(t, f.native(http.MethodPost, nativeCreate, scheme+value, `{"name":"`+scheme+`handled"}`, nil))
		if created.User.ID != ownerID {
			t.Fatalf("Bearer request handled as %q", created.User.ID)
		}
	}
}

// TestCase 291f45ca-7e00-4541-87ab-e54647643618
func TestNativeAuthenticationKeepsTransportChecks(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	before := f.fullSnapshot(t)
	// Epic 965 build note N5 (transport checks, not a criterion clause): a Bearer request without TLS or for a foreign authority is refused with 400 and no-store, before the token is read, and changes nothing.
	for label, change := range map[string]func(*http.Request){
		"without TLS":       func(r *http.Request) { r.TLS = nil },
		"foreign host":      func(r *http.Request) { r.Host = "attacker.test:8443" },
		"default port host": func(r *http.Request) { r.Host = "pilot.test" },
	} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			path := nativeCreate
			if method == http.MethodDelete {
				path = unknownTokenPath
			}
			w := f.native(method, path, "Bearer "+value, `{"name":"refused"}`, change)
			expectStatus(t, w, http.StatusBadRequest, label)
			if got := w.Header().Get("Cache-Control"); got != nativeExpectedCacheControl {
				t.Fatalf("%s %s: Cache-Control %q; want %q", label, method, got, nativeExpectedCacheControl)
			}
			if got := w.Header().Get("WWW-Authenticate"); got != "" {
				t.Fatalf("%s %s: WWW-Authenticate %q on a transport refusal", label, method, got)
			}
		}
	}
	if f.fullSnapshot(t) != before {
		t.Fatal("a request refused by the transport checks changed a token")
	}
	// Epic 965 build note N5: an unauthenticated refusal and a handled request are no-store too.
	for label, w := range map[string]*httptest.ResponseRecorder{
		"unauthenticated": f.native(http.MethodPost, nativeCreate, "", `{"name":"refused"}`, nil),
		"valid":           f.bearer(http.MethodPost, nativeCreate, value, `{"name":"over TLS"}`),
	} {
		if got := w.Header().Get("Cache-Control"); got != nativeExpectedCacheControl {
			t.Fatalf("%s: Cache-Control %q; want %q", label, got, nativeExpectedCacheControl)
		}
		if label == "valid" {
			if created := decodeCreated(t, w); created.User.ID != ownerID {
				t.Fatalf("valid request handled as %q", created.User.ID)
			}
		} else {
			expectUnauthenticated(t, w, label)
		}
	}
}

// TestCase 1ee64644-f087-4ba8-9ac3-379bbe68b8db
func TestNativeAuthenticationRefusesUnknownRevokedAndDisabled(t *testing.T) {
	f := openTokenFixture(t)
	revoked, revokedID := f.seed(t, ownerID, "revoked", []string{p1}, allOperations, nil)
	f.exec(t, "DELETE FROM "+f.schema+".api_tokens WHERE id='"+revokedID+"'")
	disabled, _ := f.seed(t, disabledID, "disabled owner", []string{p1}, allOperations, nil)
	_, _ = f.seed(t, ownerID, "untouched", []string{p1}, allOperations, nil)
	before := f.fullSnapshot(t)
	// SR-348-0 c:f2fcca51 an unknown or revoked token gets 401; neither creates, deletes or updates any token.
	for label, value := range map[string]string{"unknown": strings.Repeat("A", 43), "revoked": revoked} {
		expectUnauthenticated(t, f.bearer(http.MethodPost, nativeCreate, value, `{"name":"refused"}`), label)
		expectUnauthenticated(t, f.bearer(http.MethodDelete, unknownTokenPath, value, ""), label)
	}
	// SR-348-0 c:f2fcca51 a token whose account is disabled gets 403 and changes nothing.
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, disabled, `{"name":"refused"}`), http.StatusForbidden, "disabled account")
	expectStatus(t, f.bearer(http.MethodDelete, unknownTokenPath, disabled, ""), http.StatusForbidden, "disabled account revoke")
	if f.fullSnapshot(t) != before {
		t.Fatal("a refused token changed the stored tokens")
	}
}

// TestCase 24f28f25-d8cf-46e4-a106-d661a3aa95be
func TestTokenLastUseIsRecorded(t *testing.T) {
	f := openTokenFixture(t)
	value, id := f.seed(t, ownerID, "used token", []string{p1}, allOperations, nil)
	session := f.signIn(t, "owner")
	page := f.browser(http.MethodGet, settingsPath, session, nil, nil).Body.String()
	if !strings.Contains(page, "Never used") {
		t.Fatal("unused token is not labelled Never used")
	}
	// SR-348-0 c:dc860e3a an authenticated request records last use, also when the route then refuses it.
	f.clock.Set(time.Date(2027, 1, 15, 11, 5, 0, 0, time.UTC))
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, value, `{"scope":`), http.StatusBadRequest, "refused route")
	row, _ := f.row(t, id)
	if row.LastUsedAt == nil || !row.LastUsedAt.Equal(f.clock.Now()) {
		t.Fatalf("last use after a refused request = %v", row.LastUsedAt)
	}
	// SR-348-0 c:dc860e3a the settings page then shows it.
	page = f.browser(http.MethodGet, settingsPath, session, nil, nil).Body.String()
	if !strings.Contains(page, "2027-01-15 11:05") || strings.Contains(page, "Never used") {
		t.Fatalf("settings page does not show the last use: %q", page)
	}
	f.clock.Set(time.Date(2027, 1, 15, 12, 40, 0, 0, time.UTC))
	expectStatus(t, f.bearer(http.MethodDelete, unknownTokenPath, value, ""), http.StatusNotFound, "authenticated not found")
	if row, _ = f.row(t, id); row.LastUsedAt == nil || !row.LastUsedAt.Equal(f.clock.Now()) {
		t.Fatalf("last use after a later request = %v", row.LastUsedAt)
	}
	if page = f.browser(http.MethodGet, settingsPath, session, nil, nil).Body.String(); !strings.Contains(page, "2027-01-15 12:40") {
		t.Fatal("settings page does not show the latest use")
	}
}

// TestCase 0a11492d-0dec-474e-8290-9b098402a07a
func TestNativeAuthenticationReportsStoreUnavailable(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	before := f.fullSnapshot(t)
	f.exec(t, "REVOKE SELECT ON "+f.schema+".api_tokens FROM "+f.role)
	// SR-348-0 c:ab956601 when the token store cannot be read a native request gets 503 and changes nothing.
	for _, w := range []*httptest.ResponseRecorder{
		f.bearer(http.MethodPost, nativeCreate, value, `{"name":"during outage"}`),
		f.bearer(http.MethodDelete, unknownTokenPath, value, ""),
	} {
		expectStatus(t, w, http.StatusServiceUnavailable, "store unavailable")
		if strings.Contains(w.Body.String(), "api_tokens") || strings.Contains(w.Body.String(), "permission") {
			t.Fatalf("503 exposed the store error: %q", w.Body.String())
		}
	}
	f.exec(t, "GRANT SELECT ON "+f.schema+".api_tokens TO "+f.role)
	if f.fullSnapshot(t) != before {
		t.Fatal("a request during the outage changed a token")
	}
}

// TestCase 691ef4b1-2754-48e7-8d0d-2bc7c5fcec41
func TestNativeAuthenticationRefusesExpiredToken(t *testing.T) {
	f := openTokenFixture(t)
	expires := f.clock.Now().Add(time.Hour)
	value, _ := f.seed(t, ownerID, "expiring", []string{p1}, allOperations, &expires)
	expectStatus(t, f.bearer(http.MethodDelete, unknownTokenPath, value, ""), http.StatusNotFound, "before expiry")
	unknown := f.bearer(http.MethodDelete, unknownTokenPath, strings.Repeat("B", 43), "")
	for _, at := range []time.Time{expires, expires.Add(time.Minute)} {
		f.clock.Set(at)
		before := f.fullSnapshot(t)
		// SR-348-0 c:5fc0bbd5 an expired token gets the same 401 response as an unknown token and changes nothing.
		expired := f.bearer(http.MethodDelete, unknownTokenPath, value, "")
		if expired.Code != unknown.Code || expired.Body.String() != unknown.Body.String() ||
			expired.Header().Get("WWW-Authenticate") != unknown.Header().Get("WWW-Authenticate") {
			t.Fatalf("expired response %d %q differs from unknown %d %q", expired.Code, expired.Body.String(), unknown.Code, unknown.Body.String())
		}
		expectUnauthenticated(t, expired, "expired")
		expectUnauthenticated(t, f.bearer(http.MethodPost, nativeCreate, value, `{"name":"after expiry"}`), "expired create")
		if f.fullSnapshot(t) != before {
			t.Fatal("an expired token request changed the stored tokens")
		}
	}
}

// TestCase 1e43ef6a-ecee-4d41-89ac-f3a4fa139c09
func TestTokenScopeIsEnforcedAtUse(t *testing.T) {
	f := openTokenFixture(t)
	_, id := f.seed(t, ownerID, "scoped", []string{p1}, []string{"issue-read"}, nil)
	_, otherTokenID := f.seed(t, otherID, "other scoped", []string{p1, p3}, allOperations, nil)
	ctx := context.Background()
	principal := identity.Principal{Token: f.token(t, id), Username: "owner"}
	other := identity.Principal{Token: f.token(t, otherTokenID), Username: "other"}
	before := f.snapshot(t)
	// SR-348-0 c:002845c8 a visible project inside the scope is allowed.
	if err := f.scope.Authorize(ctx, principal.Token, identity.OperationIssueRead, p1); err != nil {
		t.Fatalf("in-scope operation refused: %v", err)
	}
	// SR-348-0 c:002845c8 an operation or a visible project outside the scope is insufficient_scope.
	for label, check := range map[string]struct {
		operation identity.Operation
		project   string
	}{"operation outside": {identity.OperationIssueReport, p1}, "visible project outside": {identity.OperationIssueRead, p2}} {
		if err := f.scope.Authorize(ctx, principal.Token, check.operation, check.project); !errors.Is(err, identity.ErrInsufficientScope) {
			t.Fatalf("%s: %v; want insufficient_scope", label, err)
		}
	}
	// SR-348-0 c:002845c8 a project the owner cannot see now is not found, whether or not it is in the token's set.
	if err := f.scope.Authorize(ctx, principal.Token, identity.OperationIssueRead, p3); !errors.Is(err, projects.ErrUnavailable) {
		t.Fatalf("invisible project outside the set: %v; want not found", err)
	}
	if err := f.scope.Authorize(ctx, other.Token, identity.OperationIssueRead, p3); !errors.Is(err, projects.ErrUnavailable) {
		t.Fatalf("invisible project inside the set: %v; want not found", err)
	}
	f.exec(t, "DELETE FROM "+f.schema+".project_members WHERE project_id='"+p1+"' AND actor_id='"+ownerID+"'")
	if err := f.scope.Authorize(ctx, principal.Token, identity.OperationIssueReport, p1); !errors.Is(err, projects.ErrUnavailable) {
		t.Fatalf("withdrawn membership: %v; want not found before insufficient_scope", err)
	}

	// SR-348-0 c:002845c8 the native adapter answers not found with 404 and insufficient_scope with 403.
	f.exec(t, "INSERT INTO "+f.schema+".project_members (project_id, actor_id) VALUES ('"+p1+"', '"+ownerID+"')")
	for _, check := range []struct {
		operation identity.Operation
		project   string
		status    int
		header    string
	}{
		{identity.OperationIssueRead, p1, 0, ""},
		{identity.OperationIssueReport, p1, http.StatusForbidden, `Bearer error="insufficient_scope"`},
		{identity.OperationIssueRead, p2, http.StatusForbidden, `Bearer error="insufficient_scope"`},
		{identity.OperationIssueRead, p3, http.StatusNotFound, ""},
	} {
		w := httptest.NewRecorder()
		allowed := f.api.Authorize(ctx, w, principal, check.operation, check.project)
		if check.status == 0 {
			if !allowed || w.Code != http.StatusOK || w.Body.Len() != 0 {
				t.Fatalf("allowed operation wrote %d %q", w.Code, w.Body.String())
			}
			continue
		}
		if allowed || w.Code != check.status || w.Header().Get("WWW-Authenticate") != check.header {
			t.Fatalf("%s on %s: allowed=%t %d %q; want %d %q", check.operation, check.project, allowed, w.Code,
				w.Header().Get("WWW-Authenticate"), check.status, check.header)
		}
	}
	// SR-348-0 c:002845c8 the token stays unchanged apart from its last use.
	if f.snapshot(t) != before {
		t.Fatal("the scope check changed a token")
	}
	if _, ok := f.row(t, id); !ok {
		t.Fatal("scoped token removed")
	}
}
