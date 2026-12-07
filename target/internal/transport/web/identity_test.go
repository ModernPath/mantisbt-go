package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
	"mantisbtmodern.local/pilot/internal/identity"
)

const (
	testAuthority = "pilot.test:8443"
	testOrigin    = "https://" + testAuthority
	testPassword  = "disposable fixture password"
)

var fixtureVerifier = sync.OnceValues(func() ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(testPassword), 12)
})

func fixtureServer(t *testing.T) (*Server, *identity.Service) {
	t.Helper()
	return fixtureServerWithClock(t, func() time.Time { return time.Unix(1_800_000_000, 0) })
}

func fixtureServerWithClock(t *testing.T, now func() time.Time) (*Server, *identity.Service) {
	t.Helper()
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := identity.New([]identity.Account{
		{ID: "actor-fixture-1", Username: "reporter", DisplayName: "Pilot Reporter", Verifier: string(hash), Enabled: true},
		{ID: "actor-fixture-disabled", Username: "disabled", Verifier: string(hash)},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	return New(sessions, testAuthority, testOrigin), sessions
}

func visit(s http.Handler, method, path, body, token string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, testOrigin+path, strings.NewReader(body))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", testOrigin)
	}
	if token != "" {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func expectResponse(t *testing.T, w *httptest.ResponseRecorder, status int, location string) {
	t.Helper()
	if w.Code != status || w.Header().Get("Location") != location {
		t.Fatalf("got status %d, Location %q; want %d, %q", w.Code, w.Header().Get("Location"), status, location)
	}
}

func credentials(username, password string) string {
	return url.Values{"username": {username}, "password": {password}}.Encode()
}

// SR-332 criterion 44b3d4c0-6023-51c6-a8bc-6673de36b1c0, TestCase f33747ae-0cae-4c53-83d8-338504a3dc73.
func TestRootRedirectUsesVerifiedSession(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	server, sessions := fixtureServerWithClock(t, func() time.Time { return now })
	begin := func() string {
		t.Helper()
		token, accepted, err := sessions.Begin("reporter", testPassword, "")
		if err != nil || !accepted {
			t.Fatalf("start test session: accepted %t, error %v", accepted, err)
		}
		return token
	}
	expired := begin()
	now = now.Add(9 * time.Hour)
	current := begin()
	revoked := begin()
	sessions.End(revoked)

	for _, tc := range []struct{ name, token, location string }{
		{"current", current, workspacePath},
		{"missing", "", signInPath},
		{"invalid", "invalid-fixture-session", signInPath},
		{"expired", expired, signInPath},
		{"revoked", revoked, signInPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := visit(server, http.MethodGet, "/?next=https%3A%2F%2Fexample.invalid", "", tc.token, nil)
			expectResponse(t, response, http.StatusSeeOther, tc.location)
			if response.Header().Get("Cache-Control") != "no-store" || len(response.Result().Cookies()) != 0 {
				t.Fatal("root must be non-cacheable and must not change the session cookie")
			}
		})
	}
	unsupported := visit(server, http.MethodPost, "/", "", current, nil)
	expectResponse(t, unsupported, http.StatusMethodNotAllowed, "")
	if unsupported.Header().Get("Allow") != "GET" {
		t.Fatalf("got Allow %q, want GET", unsupported.Header().Get("Allow"))
	}
	wrongHost := visit(server, http.MethodGet, "/", "", current, func(r *http.Request) { r.Host = "other.test" })
	expectResponse(t, wrongHost, http.StatusBadRequest, "")
	plaintext := visit(server, http.MethodGet, "/", "", current, func(r *http.Request) { r.TLS = nil })
	expectResponse(t, plaintext, http.StatusBadRequest, "")
}

// UR-266-0 criterion 8b6b42bd-96d2-44ee-89fc-4b12d3696c18; TestCase db8e1070-6eb4-4448-8261-7768d7be7126.
func TestSignInAndProtectedWorkspace(t *testing.T) {
	s, _ := fixtureServer(t)
	page := visit(s, http.MethodGet, "/workspace/sign-in", "", "", nil)
	expectResponse(t, page, http.StatusOK, "")
	for _, marker := range []string{`for="username"`, `for="password"`, `action="/workspace/sign-in"`} {
		if !strings.Contains(page.Body.String(), marker) {
			t.Errorf("sign-in page missing %s", marker)
		}
	}
	signedIn := visit(s, http.MethodPost, "/workspace/sign-in", credentials("reporter", testPassword), "", nil)
	expectResponse(t, signedIn, http.StatusSeeOther, "/workspace")
	cookies := signedIn.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("expected one new session cookie")
	}
	cookie := cookies[0]
	if cookie.Name != sessionCookie || !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" ||
		cookie.Domain != "" || cookie.SameSite != http.SameSiteLaxMode || cookie.Value == "" {
		t.Fatal("invalid session cookie attributes")
	}
	workspace := visit(s, http.MethodGet, "/workspace", "", cookie.Value, nil)
	expectResponse(t, workspace, http.StatusOK, "")
	if !strings.Contains(workspace.Body.String(), `action="/workspace/sign-out"`) ||
		!strings.Contains(workspace.Body.String(), ">Sign out<") {
		t.Fatal("protected workspace lacks the visible sign-out form")
	}
}

// UR-266-0 criterion 771b7052-cbbc-4eea-b890-0f0a62fd1bb6; TestCase 6cc05798-a98f-42d3-97e8-4af6807b254d.
func TestSignOutRevokesAndRefusalsPreserveSession(t *testing.T) {
	s, sessions := fixtureServer(t)
	token, _, _ := sessions.Begin("reporter", testPassword, "")
	badOrigin := visit(s, http.MethodPost, "/workspace/sign-out", "", token, func(r *http.Request) {
		r.Header.Set("Origin", "null")
	})
	expectResponse(t, badOrigin, http.StatusForbidden, "")
	if badOrigin.Body.String() != "Request origin not allowed.\n" || len(badOrigin.Result().Cookies()) != 0 {
		t.Fatal("wrong-origin sign-out did not return the exact refusal")
	}
	expectResponse(t, visit(s, http.MethodGet, "/workspace", "", token, nil), http.StatusOK, "")
	for _, form := range []struct{ path, body string }{{"/workspace/sign-out", "%"}, {"/workspace/sign-out?%ZZ", ""}} {
		token, _, _ = sessions.Begin("reporter", testPassword, "")
		refused := visit(s, http.MethodPost, form.path, form.body, token, nil)
		expectResponse(t, refused, http.StatusBadRequest, "")
		if refused.Body.String() != "Invalid sign-out request.\n" || len(refused.Result().Cookies()) != 0 {
			t.Fatal("malformed sign-out did not return the exact refusal")
		}
		expectResponse(t, visit(s, http.MethodGet, "/workspace", "", token, nil), http.StatusOK, "")
	}
	token, _, _ = sessions.Begin("reporter", testPassword, "")
	success := visit(s, http.MethodPost, "/workspace/sign-out", "", token, nil)
	expectResponse(t, success, http.StatusSeeOther, "/workspace/sign-in")
	cookies := success.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || cookies[0].MaxAge >= 0 {
		t.Fatal("sign-out did not expire the session cookie")
	}
	repeated := visit(s, http.MethodPost, "/workspace/sign-out", "", token, nil)
	expectResponse(t, repeated, http.StatusSeeOther, "/workspace/sign-in")
	if repeated.Header().Get("Set-Cookie") != success.Header().Get("Set-Cookie") {
		t.Fatal("repeated sign-out did not expire the session cookie in the same way")
	}
	expectResponse(t, visit(s, http.MethodGet, "/workspace", "", token, nil), http.StatusSeeOther, "/workspace/sign-in")
}

// SR-323-0 criterion fa164de6-2f66-4ea6-ac3d-46b64aaf1ed5; TestCase b5fda6b2-261c-4e75-bbb8-965b9d9750ee.
func TestSignInRefusalBoundaries(t *testing.T) {
	s, sessions := fixtureServer(t)
	token, _, _ := sessions.Begin("reporter", testPassword, "")
	valid := credentials("reporter", testPassword)
	nearLimit := "username=" + strings.Repeat("x", 16384-len("username=&password=x")) + "&password=x"
	for _, tc := range []struct {
		name, path, body, text string
		status                 int
		change                 func(*http.Request)
	}{
		{"hostile Host", "/workspace/sign-in", valid, "Invalid request authority.\n", 400, func(r *http.Request) { r.Host = "other.test" }},
		{"missing Origin", "/workspace/sign-in", valid, "Request origin not allowed.\n", 403, func(r *http.Request) { r.Header.Del("Origin") }},
		{"duplicated Origin", "/workspace/sign-in", valid, "Request origin not allowed.\n", 403, func(r *http.Request) { r.Header.Add("Origin", testOrigin) }},
		{"comma Origin", "/workspace/sign-in", valid, "Request origin not allowed.\n", 403, func(r *http.Request) { r.Header.Set("Origin", testOrigin+","+testOrigin) }},
		{"media type", "/workspace/sign-in", valid, "Submit the sign-in form.\n", 415, func(r *http.Request) { r.Header.Set("Content-Type", "application/json") }},
		{"streamed overflow", "/workspace/sign-in", nearLimit + "x", "Sign-in form too large.\n", 413, func(r *http.Request) { r.ContentLength = -1 }},
		{"accepted exact bound", "/workspace/sign-in", nearLimit, "", 401, nil},
		{"bad query", "/workspace/sign-in?username=x", valid, "Invalid sign-in request.\n", 400, nil},
		{"bad escape", "/workspace/sign-in", "username=%ZZ&password=x", "Invalid sign-in request.\n", 400, nil},
		{"repeated", "/workspace/sign-in", valid + "&username=x", "Invalid sign-in request.\n", 400, nil},
		{"unrecognized", "/workspace/sign-in", valid + "&project=x", "Invalid sign-in request.\n", 400, nil},
		{"invalid UTF-8", "/workspace/sign-in", "username=%FF&password=x", "Invalid sign-in request.\n", 400, nil},
		{"NUL", "/workspace/sign-in", "username=reporter&password=%00", "Invalid sign-in request.\n", 400, nil},
		{"disabled", "/workspace/sign-in", credentials("disabled", testPassword), "", 401, nil},
		{"wrong password", "/workspace/sign-in", credentials("reporter", "incorrect"), "", 401, nil},
		{"unknown actor", "/workspace/sign-in", credentials("absent", testPassword), "", 401, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := visit(s, http.MethodPost, tc.path, tc.body, token, tc.change)
			expectResponse(t, out, tc.status, "")
			if len(out.Result().Cookies()) != 0 {
				t.Fatal("refusal updated session cookie")
			}
			if tc.text != "" && out.Body.String() != tc.text {
				t.Fatalf("unexpected error body: %q", out.Body.String())
			}
			if tc.status == 401 && (!strings.Contains(out.Body.String(), "Sign-in failed.") ||
				strings.Contains(out.Body.String(), testPassword)) {
				t.Fatal("credential refusal leaked input or removed retry form")
			}
			expectResponse(t, visit(s, http.MethodGet, "/workspace", "", token, nil), http.StatusOK, "")
		})
	}
}

func TestTLSListenerRejectsPlainHTTPBeforeDispatch(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.TLS == nil || r.TLS.Version < tls.VersionTLS12 {
			t.Error("observed non-TLS dispatch")
		}
	}))
	defer server.Close()
	resp, err := http.Get("http" + strings.TrimPrefix(server.URL, "https"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || calls != 0 {
		t.Fatal("plaintext reached the protected HTTP handler")
	}
}
