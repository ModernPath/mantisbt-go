// Package api is the native JSON adapter. It authenticates only explicit
// Bearer tokens through Identity and never reads browser cookies.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

const (
	prefix         = "/api/"
	ownTokenPath   = "/api/v1/users/me/token"
	maxNativeBytes = 16384
)

// Tokens is Identity's token operations used by the native adapter.
type Tokens interface {
	Authenticate(ctx context.Context, value string) (identity.Principal, error)
	Create(ctx context.Context, request identity.CreateRequest) (identity.Issued, error)
	Revoke(ctx context.Context, owner, id string) (identity.Token, error)
}

// Scope checks a token-authenticated operation on a project.
type Scope interface {
	Authorize(ctx context.Context, token identity.Token, operation identity.Operation, projectID string) error
}

type Server struct {
	tokens    Tokens
	scope     Scope
	authority string
}

func New(tokens Tokens, scope Scope, authority string) *Server {
	return &Server{tokens: tokens, scope: scope, authority: authority}
}

// Mount serves the native API under /api/ and every other path through browser.
func Mount(browser http.Handler, native *Server) http.Handler {
	if native == nil {
		return browser
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := r.URL.EscapedPath(); path == "/api" || strings.HasPrefix(path, prefix) {
			native.ServeHTTP(w, r)
			return
		}
		browser.ServeHTTP(w, r)
	})
}

// ServeHTTP keeps the TLS and canonical-authority checks of the browser
// adapter, then authenticates the Bearer token before routing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || r.Host != s.authority {
		writeError(w, http.StatusBadRequest, "Invalid request authority.")
		return
	}
	value, ok := bearer(r)
	if !ok {
		unauthenticated(w)
		return
	}
	principal, err := s.tokens.Authenticate(r.Context(), value)
	switch {
	case errors.Is(err, identity.ErrUnauthenticated):
		unauthenticated(w) // SR-348-0 c:f2fcca51 c:5fc0bbd5
		return
	case errors.Is(err, identity.ErrAccountDisabled):
		writeError(w, http.StatusForbidden, "Access denied.") // SR-348-0 c:f2fcca51
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "Service unavailable.") // SR-348-0 c:ab956601
		return
	}

	path := r.URL.EscapedPath()
	switch {
	case path == ownTokenPath:
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		s.create(w, r, principal)
	case strings.HasPrefix(path, ownTokenPath+"/") && !strings.Contains(path[len(ownTokenPath)+1:], "/"):
		if r.Method != http.MethodDelete {
			methodNotAllowed(w, "DELETE")
			return
		}
		s.revoke(w, r, principal, path[len(ownTokenPath)+1:])
	default:
		writeError(w, http.StatusNotFound, "Not found.")
	}
}

// bearer reads exactly one "Authorization: Bearer <value>" header
// (SR-348-0 c:c2d28d16). Cookies and bare values are never read.
func bearer(r *http.Request) (string, bool) {
	headers := r.Header.Values("Authorization")
	if len(headers) != 1 {
		return "", false
	}
	scheme, value, found := strings.Cut(headers[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || value == "" || strings.ContainsAny(value, " \t") {
		return "", false
	}
	return value, true
}

type createBody struct {
	Name  *string `json:"name"`
	Scope *struct {
		Projects   []string `json:"projects"`
		Operations []string `json:"operations"`
	} `json:"scope"`
	ExpiresAt json.RawMessage `json:"expires_at"`
}

type tokenResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Token     string     `json:"token"`
	Scope     scopeBody  `json:"scope"`
	ExpiresAt *time.Time `json:"expires_at"`
	User      userBody   `json:"user"`
}

type scopeBody struct {
	Projects   []string `json:"projects"`
	Operations []string `json:"operations"`
}

type userBody struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// create is POST /api/v1/users/me/token (UR-288-0 c:a713b099, SR-351-0).
func (s *Server) create(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
	request, ok := readCreate(w, r)
	if !ok {
		return
	}
	request.Owner = principal.Token.OwnerID
	request.Presenting = &principal.Token // SR-351-0 c:b067c685
	issued, err := s.tokens.Create(r.Context(), request)
	if err != nil {
		writeTokenError(w, err)
		return
	}
	operations := make([]string, len(issued.Token.Scope.Operations))
	for i, operation := range issued.Token.Scope.Operations {
		operations[i] = string(operation)
	}
	// UR-288-0 c:a713b099 the plain value appears only in this response.
	writeJSON(w, http.StatusCreated, tokenResponse{
		ID: issued.Token.ID, Name: issued.Token.Name, Token: issued.Value,
		Scope:     scopeBody{Projects: issued.Token.Scope.Projects, Operations: operations},
		ExpiresAt: issued.Token.ExpiresAt,
		User:      userBody{ID: principal.Token.OwnerID, Name: principal.Username},
	})
}

// readCreate decodes the 16 KiB JSON create body (SR-351-0 c:f9b7f369 step 1).
func readCreate(w http.ResponseWriter, r *http.Request) (identity.CreateRequest, bool) {
	var request identity.CreateRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
	if err != nil || len(raw) > maxNativeBytes {
		writeError(w, http.StatusBadRequest, "Invalid request body.")
		return request, false
	}
	var body createBody
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			writeError(w, http.StatusBadRequest, "Invalid request body.")
			return request, false
		}
	}
	if body.Name != nil {
		request.Name = *body.Name
	}
	if body.Scope != nil {
		request.Projects = body.Scope.Projects
		request.Operations = body.Scope.Operations
	}
	if body.ExpiresAt != nil {
		request.Expiry.Set = true
		if string(body.ExpiresAt) != "null" {
			var text string
			if json.Unmarshal(body.ExpiresAt, &text) != nil {
				writeError(w, http.StatusBadRequest, "Invalid expires_at.")
				return request, false
			}
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid expires_at.") // SR-351-0 c:f0baf098
				return request, false
			}
			request.Expiry.At = &at
		}
	}
	return request, true
}

// revoke is DELETE /api/v1/users/me/token/{token_id} (SR-350-0 c:85773701).
func (s *Server) revoke(w http.ResponseWriter, r *http.Request, principal identity.Principal, tokenID string) {
	if _, err := s.tokens.Revoke(r.Context(), principal.Token.OwnerID, tokenID); err != nil {
		writeTokenError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Authorize applies the token scope check and writes the native refusal: a
// project the owner cannot see now is 404, a scope refusal 403
// insufficient_scope (SR-348-0 c:002845c8). It returns true when allowed.
func (s *Server) Authorize(ctx context.Context, w http.ResponseWriter, principal identity.Principal, operation identity.Operation, projectID string) bool {
	err := s.scope.Authorize(ctx, principal.Token, operation, projectID)
	switch {
	case err == nil:
		return true
	case errors.Is(err, projects.ErrUnavailable):
		writeError(w, http.StatusNotFound, "Project not found.")
	case errors.Is(err, identity.ErrInsufficientScope):
		insufficientScope(w)
	default:
		writeError(w, http.StatusServiceUnavailable, "Service unavailable.")
	}
	return false
}

func writeTokenError(w http.ResponseWriter, err error) {
	var invalid identity.InvalidTokenRequest
	switch {
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, invalid.Reason)
	case errors.Is(err, identity.ErrInsufficientScope):
		insufficientScope(w) // SR-351-0 c:b067c685
	case errors.Is(err, identity.ErrAccountProtected):
		writeError(w, http.StatusForbidden, "User is protected.") // SR-351-0 c:4cba73fc, SR-350-0 c:a02d36c7
	case errors.Is(err, identity.ErrAccountDisabled):
		writeError(w, http.StatusForbidden, "Access denied.")
	case errors.Is(err, identity.ErrTokenNotFound):
		writeError(w, http.StatusNotFound, "Token doesn't exist.") // SR-350-0 c:85773701
	default:
		writeError(w, http.StatusServiceUnavailable, "Service unavailable.")
	}
}

func unauthenticated(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, "Valid API token required.")
}

func insufficientScope(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
	writeError(w, http.StatusForbidden, "The token's scope does not allow this request.")
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeError(w, http.StatusMethodNotAllowed, "Method not allowed.")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"message": message})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
