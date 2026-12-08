package api_test

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// legacyCache is the legacy CacheMiddleware directive (Epic 967 SR-389).
const legacyCache = "no-store, no-cache, must-revalidate, max-age=0"

// defaultVersion is the X-Mantis-Version without a configured version (SR-389 c:838be91a).
const defaultVersion = "2.30.0-dev"

// envelope is a decoded native refusal body (Epic 967 SR-391).
type envelope struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Fields  []string `json:"fields"`
}

// expectEnvelope checks the status, the JSON headers and that the body is
// exactly {"code","message"} plus "fields" when fields is not nil.
func expectEnvelope(t *testing.T, w *httptest.ResponseRecorder, status int, code string, fields []string, label string) envelope {
	t.Helper()
	expectStatus(t, w, status, label)
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("%s: Content-Type %q; want application/json", label, got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("%s: X-Content-Type-Options %q; want nosniff", label, got)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil {
		t.Fatalf("%s: body %q is not a JSON object: %v", label, w.Body.String(), err)
	}
	want := []string{"code", "message"}
	if fields != nil {
		want = append(want, "fields")
	}
	got := make([]string, 0, len(keys))
	for key := range keys {
		got = append(got, key)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: body keys %v in %q; want %v", label, got, w.Body.String(), want)
	}
	var body envelope
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: %v", label, err)
	}
	if body.Code != code || body.Message == "" {
		t.Fatalf("%s: body %q; want code %q with a message", label, w.Body.String(), code)
	}
	if fields != nil && !slices.Equal(body.Fields, fields) {
		t.Fatalf("%s: fields %v; want %v", label, body.Fields, fields)
	}
	return body
}

// expectMetadata checks the headers every native response carries; version
// "" means the response must not carry X-Mantis-Version (offline).
func expectMetadata(t *testing.T, w *httptest.ResponseRecorder, version, label string) string {
	t.Helper()
	if got := w.Header().Get("Cache-Control"); got != legacyCache {
		t.Fatalf("%s: Cache-Control %q; want %q", label, got, legacyCache)
	}
	id := w.Header().Get("X-Request-Id")
	if len(id) < 16 {
		t.Fatalf("%s: X-Request-Id %q; want a random request ID", label, id)
	}
	if got, present := w.Header()["X-Mantis-Version"]; version == "" && present {
		t.Fatalf("%s: X-Mantis-Version %q while offline", label, got)
	} else if version != "" && w.Header().Get("X-Mantis-Version") != version {
		t.Fatalf("%s: X-Mantis-Version %q; want %q", label, w.Header().Get("X-Mantis-Version"), version)
	}
	if strings.Contains(w.Body.String(), id) {
		t.Fatalf("%s: body %q holds the request ID", label, w.Body.String())
	}
	return id
}
