package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
)

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIResponseHeaders.
func TestNativeMetadataHeadersOnEveryResponse(t *testing.T) {
	native := New(helperTokens{}, nil, "native.test")
	native.Handle(http.MethodGet, "/api/v1/no-body", func(w http.ResponseWriter, _ *http.Request, _ identity.Principal) {
		w.WriteHeader(http.StatusNoContent)
	})
	browser := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
	server := Mount(browser, native)
	seen := map[string]bool{}
	for _, example := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/v1/no-body", 204}, {"HEAD", "/api/v1/no-body", 405}, {"GET", "/api/v1/missing", 404}, {"GET", "/api", 404},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, nativeHelperRequest(example.method, example.path))
		header := response.Header()
		requestID := header.Get("X-Request-Id")
		if response.Code != example.status || header.Get("Cache-Control") != "no-store, no-cache, must-revalidate, max-age=0" ||
			header.Get("X-Mantis-Version") != "2.30.0-dev" || requestID == "" || seen[requestID] || strings.Contains(response.Body.String(), requestID) {
			t.Errorf("path %s = status %d, headers %v, body %s", example.path, response.Code, header, response.Body.String())
		}
		seen[requestID] = true
	}
	for _, path := range []string{"/readyz", "/workspace"} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, nativeHelperRequest(http.MethodGet, path))
		if response.Code != http.StatusAccepted || len(response.Header()) != 0 {
			t.Errorf("non-native response %s unexpectedly became part of the API: %d %v", path, response.Code, response.Header())
		}
	}
}

func TestNativeRegisteredRouteRejectsOversizeEvenWithoutReading(t *testing.T) {
	native := New(helperTokens{}, nil, "native.test")
	native.Handle(http.MethodGet, "/api/v1/body", func(w http.ResponseWriter, _ *http.Request, _ identity.Principal) {
		w.WriteHeader(http.StatusNoContent)
	})
	for _, length := range []int{maxNativeBytes, maxNativeBytes + 1} {
		request := httptest.NewRequest(http.MethodGet, "https://native.test/api/v1/body", strings.NewReader(strings.Repeat("x", length)))
		request.ContentLength = -1
		request.Header.Set("Authorization", "Bearer fixture")
		w := httptest.NewRecorder()
		native.ServeHTTP(w, request)
		if length == maxNativeBytes && w.Code != http.StatusNoContent ||
			length > maxNativeBytes && (w.Code != 400 || !strings.Contains(w.Body.String(), `"code":"validation_failed"`)) {
			t.Errorf("stream of %d returned HTTP %d %s", length, w.Code, w.Body.String())
		}
	}
}

type nativeRefusalTokens struct {
	authenticateError, createError, revokeError error
}

func (s nativeRefusalTokens) Authenticate(context.Context, string) (identity.Principal, error) {
	return identity.Principal{Token: identity.Token{OwnerID: "owner"}}, s.authenticateError
}

func (s nativeRefusalTokens) Create(context.Context, identity.CreateRequest) (identity.Issued, error) {
	return identity.Issued{}, s.createError
}

func (s nativeRefusalTokens) Revoke(context.Context, string, string) (identity.Token, error) {
	return identity.Token{}, s.revokeError
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIErrorEnvelopeCodes.
func TestNativeTokenRefusalsUseExactEnvelope(t *testing.T) {
	for _, example := range []struct {
		name, method, body, code, authenticate, message string
		status                                          int
		tokens                                          nativeRefusalTokens
		rejectAuthority                                 bool
	}{
		{"transport", "POST", "", "invalid_request", "", "Invalid request authority.", 400, nativeRefusalTokens{}, true},
		{"malformed", "POST", "{", "validation_failed", "", "Invalid request body.", 400, nativeRefusalTokens{}, false},
		{"oversized", "POST", strings.Repeat("x", maxNativeBytes+1), "validation_failed", "", "Invalid request body.", 400, nativeRefusalTokens{}, false},
		{"expiry", "POST", `{"expires_at":"bad"}`, "validation_failed", "", "Invalid expires_at.", 400, nativeRefusalTokens{}, false},
		{"token validation", "POST", "{}", "validation_failed", "", "Invalid title.", 400, nativeRefusalTokens{createError: identity.InvalidTokenRequest{Reason: "Invalid title."}}, false},
		{"unknown or expired", "POST", "{}", "unauthenticated", "Bearer", "Valid API token required.", 401, nativeRefusalTokens{authenticateError: identity.ErrUnauthenticated}, false},
		{"disabled", "POST", "{}", "account_disabled", "", "Access denied.", 403, nativeRefusalTokens{authenticateError: identity.ErrAccountDisabled}, false},
		{"protected", "POST", "{}", "account_protected", "", "User is protected.", 403, nativeRefusalTokens{createError: identity.ErrAccountProtected}, false},
		{"scope", "POST", "{}", "insufficient_scope", `Bearer error="insufficient_scope"`, "The token's scope does not allow this request.", 403, nativeRefusalTokens{createError: identity.ErrInsufficientScope}, false},
		{"unknown token target", "DELETE", "", "not_found", "", "Token doesn't exist.", 404, nativeRefusalTokens{revokeError: identity.ErrTokenNotFound}, false},
		{"identity store", "POST", "{}", "unavailable", "", "Service unavailable.", 503, nativeRefusalTokens{authenticateError: identity.ErrTokenStore}, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			server := New(example.tokens, nil, "native.test")
			target := ownTokenPath
			if example.method == http.MethodDelete {
				target += "/candidate"
			}
			request := httptest.NewRequest(example.method, "https://native.test"+target, strings.NewReader(example.body))
			request.Header.Set("Authorization", "Bearer fixture")
			if example.rejectAuthority {
				request.Host = "foreign.test"
			}
			w := httptest.NewRecorder()
			server.ServeHTTP(w, request)
			wantBody := fmt.Sprintf("{\"code\":%q,\"message\":%q}\n", example.code, example.message)
			if w.Code != example.status || w.Body.String() != wantBody || w.Header().Get("WWW-Authenticate") != example.authenticate ||
				w.Header().Get("Content-Type") != "application/json" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("token refusal HTTP %d %v %s, want HTTP %d %s", w.Code, w.Header(), w.Body.String(), example.status, wantBody)
			}
		})
	}
}
