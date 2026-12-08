package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"mantisbtmodern.local/pilot/internal/transport/api"
)

type ready bool

func (r ready) Ready() bool { return bool(r) }

type flowResponse struct {
	status int
	header http.Header
	body   string
}

// httpsEntry serves the fixture's mounted handler over a real TLS listener
// and sends requests for the canonical authority to it; restart runs a
// configuration change while no request is served.
func httpsEntry(t *testing.T, f *tokenFixture) (send func(method, path, token string) flowResponse, restart func(func())) {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		f.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	restart = func(change func()) {
		mu.Lock()
		defer mu.Unlock()
		change()
	}
	return func(method, path, token string) flowResponse {
		t.Helper()
		r, err := http.NewRequest(method, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = authority
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return flowResponse{status: response.StatusCode, header: response.Header, body: string(body)}
	}, restart
}

func codeOf(t *testing.T, body string) string {
	t.Helper()
	var e envelope
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("body %q: %v", body, err)
	}
	return e.Code
}

// TestCase bbe85e43-d707-4d9e-9a4b-89df8b4f2877
func TestNativeAPIServiceMetadataFlow(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "integration", []string{p1}, allOperations, nil)
	send, _ := httpsEntry(t, f)
	me := send(http.MethodGet, "/api/v1/users/me", value)
	nope := send(http.MethodGet, "/api/v1/nope", value)
	// UR-321 c:71fcda0c both responses carry X-Mantis-Version, the legacy Cache-Control and a distinct X-Request-Id.
	for label, r := range map[string]flowResponse{"users/me": me, "nope": nope} {
		if r.header.Get("X-Mantis-Version") != defaultVersion || r.header.Get("Cache-Control") != legacyCache || r.header.Get("X-Request-Id") == "" {
			t.Fatalf("%s headers %v", label, r.header)
		}
	}
	if me.header.Get("X-Request-Id") == nope.header.Get("X-Request-Id") {
		t.Fatal("the two responses share a request ID")
	}
	// UR-321 c:71fcda0c the first is 200 with the account.
	var account meBody
	if me.status != http.StatusOK || json.Unmarshal([]byte(me.body), &account) != nil || account.ID != ownerID || account.Username != "owner" {
		t.Fatalf("users/me %d %q", me.status, me.body)
	}
	// UR-321 c:71fcda0c the second is 404 {"code":"not_found","message":...} holding no request ID.
	if nope.status != http.StatusNotFound || codeOf(t, nope.body) != "not_found" || !strings.Contains(nope.body, `"message":`) ||
		strings.Contains(nope.body, nope.header.Get("X-Request-Id")) || strings.Contains(nope.body, "request") {
		t.Fatalf("unknown route %d %q", nope.status, nope.body)
	}
}

// TestCase 69953a52-a7d6-4691-8879-525377329313
func TestNativeAPIOfflineAndDisabledFlow(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "integration", []string{p1}, allOperations, nil)
	send, restart := httpsEntry(t, f)
	for _, readiness := range []ready{true, false} {
		restart(func() { f.web.AttachReadiness(readiness) })
		want := http.StatusOK
		if !readiness {
			want = http.StatusServiceUnavailable
		}
		// UR-321 c:f0c66190 started offline: 503 service_offline without X-Mantis-Version.
		restart(func() { f.mount(api.Options{Offline: true}) })
		offline := send(http.MethodGet, "/api/v1/users/me", value)
		if offline.status != http.StatusServiceUnavailable || codeOf(t, offline.body) != "service_offline" {
			t.Fatalf("offline %d %q", offline.status, offline.body)
		}
		if _, present := offline.header["X-Mantis-Version"]; present {
			t.Fatal("offline response carries X-Mantis-Version")
		}
		// UR-321 c:f0c66190 /readyz keeps its own result.
		if r := send(http.MethodGet, "/readyz", ""); r.status != want {
			t.Fatalf("offline: /readyz %d; want %d", r.status, want)
		}
		// UR-321 c:f0c66190 started with the native API disabled: 503 api_disabled with X-Mantis-Version.
		restart(func() { f.mount(api.Options{Disabled: true}) })
		disabled := send(http.MethodGet, "/api/v1/users/me", value)
		if disabled.status != http.StatusServiceUnavailable || codeOf(t, disabled.body) != "api_disabled" ||
			disabled.header.Get("X-Mantis-Version") != defaultVersion {
			t.Fatalf("disabled %d %q %v", disabled.status, disabled.body, disabled.header)
		}
		if r := send(http.MethodGet, "/readyz", ""); r.status != want {
			t.Fatalf("disabled: /readyz %d; want %d", r.status, want)
		}
	}
}
