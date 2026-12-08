package compat_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/transport/api"
	"mantisbtmodern.local/pilot/internal/transport/compat"
)

type stubNativeTokens struct{}

func (stubNativeTokens) Authenticate(_ context.Context, value string) (identity.Principal, error) {
	if value == "ok-token" {
		return identity.Principal{
			Username: "pilot",
			Token:    identity.Token{ID: "tok-1", OwnerID: "actor-1", Name: "test"},
		}, nil
	}
	return identity.Principal{}, identity.ErrTokenNotFound
}

func (stubNativeTokens) Create(context.Context, identity.CreateRequest) (identity.Issued, error) {
	return identity.Issued{}, nil
}

func (stubNativeTokens) Revoke(context.Context, string, string) (identity.Token, error) {
	return identity.Token{}, nil
}

type stubProfiles struct{}

func (stubProfiles) Profile(actorID string) (identity.Profile, bool) {
	return identity.Profile{Username: "pilot", DisplayName: "Pilot"}, true
}

func TestLegacyRetirementScenario(t *testing.T) {
	const authority = "pilot.test:8443"
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	native := api.New(stubNativeTokens{}, nil, authority, api.Options{Profiles: stubProfiles{}})

	disabled := compat.New(nil, nil, nil, nil, nil, authority, compat.Config{}, time.Now)
	handler := compat.Mount(api.Mount(next, native), disabled)

	for _, path := range []string{"/api/rest/issues", "/api/rest/issues/1", "/api/soap/mantisconnect"} {
		r := httptest.NewRequest(http.MethodGet, "https://"+authority+path, nil)
		r.TLS = &tls.ConnectionState{}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound {
			t.Fatalf("disabled %s: got %d, want 404", path, w.Code)
		}
	}

	rNative := httptest.NewRequest(http.MethodGet, "https://"+authority+"/api/v1/users/me", nil)
	rNative.TLS = &tls.ConnectionState{}
	rNative.Header.Set("Authorization", "Bearer ok-token")
	wNative := httptest.NewRecorder()
	handler.ServeHTTP(wNative, rNative)
	if wNative.Code != http.StatusOK {
		t.Fatalf("native /api/v1/users/me: got %d, want 200 (%s)", wNative.Code, wNative.Body.String())
	}
}

func TestCompatSunsetRefusesLegacyKeepsNative(t *testing.T) {
	const authority = "pilot.test:8443"
	now := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)
	sunset := now.Add(-1 * time.Hour)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	native := api.New(stubNativeTokens{}, nil, authority, api.Options{Profiles: stubProfiles{}})
	cfg := compat.Config{
		Enabled:   true,
		Consumers: map[string]time.Time{"legacy-ci": sunset},
	}
	retired := compat.New(nil, nil, nil, nil, nil, authority, cfg, func() time.Time { return now })
	handler := compat.Mount(api.Mount(next, native), retired)

	r := httptest.NewRequest(http.MethodGet, "https://"+authority+"/api/rest/issues", nil)
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("X-Mantis-Consumer", "legacy-ci")
	r.Header.Set("Authorization", "Bearer ok-token")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusGone {
		t.Fatalf("sunset elapsed: got %d, want 410", w.Code)
	}

	rNative := httptest.NewRequest(http.MethodGet, "https://"+authority+"/api/v1/users/me", nil)
	rNative.TLS = &tls.ConnectionState{}
	rNative.Header.Set("Authorization", "Bearer ok-token")
	wNative := httptest.NewRecorder()
	handler.ServeHTTP(wNative, rNative)
	if wNative.Code != http.StatusOK {
		t.Fatalf("native passthrough: got %d, want 200", wNative.Code)
	}
}
