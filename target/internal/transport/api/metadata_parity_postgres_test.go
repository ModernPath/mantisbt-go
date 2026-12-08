package api_test

import (
	_ "embed"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"

	"mantisbtmodern.local/pilot/internal/transport/api"
)

//go:embed testdata/legacy-service-metadata.json
var pinnedServiceMetadata []byte

type capturedServiceMetadata struct {
	Status       int     `json:"status"`
	Version      *string `json:"version"`
	CacheControl string  `json:"cache_control"`
	Reason       string  `json:"reason"`
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIServiceMetadataFlow and
// TestNativeAPIOfflineAndDisabledFlow. Replay the pinned bearer observations
// of the legacy own-account route through the ordinary native TLS entry point.
// Route, response language, browser-session override and identity fields are
// outside this comparison. Status, cache directive and version are exact.
func TestNativeServiceMetadataLegacyParityPostgres(t *testing.T) {
	capture := pinnedServiceMetadata
	if source := os.Getenv("MANTIS_967_METADATA_CAPTURE"); source != "" {
		var err error
		capture, err = os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(capture, &legacy); err != nil || string(legacy["legacy_reference"]) != `"3c2f93d64fee9783154415b1aee99f733818601e"` {
		t.Fatalf("expected the approved legacy reference in the capture: %v", err)
	}
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "metadata parity", []string{p1}, allOperations, nil)
	for _, phase := range []struct {
		key               string
		offline, disabled bool
	}{
		{"enabled", false, false},
		{"rest_disabled", false, true},
		{"maintenance_with_rest_enabled", true, false},
		{"maintenance_with_rest_disabled", true, true},
		{"restored", false, false},
	} {
		t.Run(phase.key, func(t *testing.T) {
			var expected struct{ Bearer capturedServiceMetadata }
			if err := json.Unmarshal(legacy[phase.key], &expected); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewTLSServer(api.Mount(f.handler, api.New(f.tokens, f.scope, authority, api.Options{
				Profiles: f.sessions, Offline: phase.offline, Disabled: phase.disabled,
			})))
			defer server.Close()
			status, headers, body := nativeTLSRead(t, server, "/api/v1/users/me", value)
			version := ""
			if expected.Bearer.Version != nil {
				version = *expected.Bearer.Version
			}
			if status != expected.Bearer.Status || headers.Get("Cache-Control") != expected.Bearer.CacheControl || headers.Get("X-Mantis-Version") != version {
				t.Fatalf("native metadata HTTP %d cache=%q version=%q does not match legacy HTTP %d cache=%q version=%q",
					status, headers.Get("Cache-Control"), headers.Get("X-Mantis-Version"), expected.Bearer.Status, expected.Bearer.CacheControl, version)
			}
			// Legacy reports textual reasons. The target's corresponding states
			// use stable JSON error codes instead of reason phrases.
			code, known := map[string]string{"OK": "", "API disabled": "api_disabled", "Mantis Offline": "service_offline"}[expected.Bearer.Reason]
			var envelope struct{ Code string }
			if err := json.Unmarshal([]byte(body), &envelope); err != nil || !known || envelope.Code != code {
				t.Fatalf("native reason %q does not match legacy phase %q: %v", envelope.Code, expected.Bearer.Reason, err)
			}
		})
	}
}
