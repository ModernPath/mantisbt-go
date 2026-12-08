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
	"path"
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

// AuthorizedHandler receives the authenticated token principal. Call Authorize
// separately for operations on a project.
type AuthorizedHandler func(http.ResponseWriter, *http.Request, identity.Principal)

type nativeRoute struct {
	methods  []string
	handlers map[string]AuthorizedHandler
}

type principalKey struct{}

// AccountProfiles exposes only the safe projection for a verified owner.
type AccountProfiles interface {
	Profile(actorID string) (identity.Profile, bool)
}

// Options captures native availability and account composition at startup.
type Options struct {
	Offline    bool
	Disabled   bool
	Version    string
	Profiles   AccountProfiles
	WriteFence bool
	CohortGate func(actorID string) bool
}

type Server struct {
	options   Options
	routes    *http.ServeMux
	patterns  map[string]*nativeRoute
	tokens    Tokens
	scope     Scope
	authority string
}

func New(tokens Tokens, scope Scope, authority string, options ...Options) *Server {
	var config Options
	if len(options) > 0 {
		config = options[0]
	}
	if config.Version == "" {
		config.Version = defaultNativeVersion
	}
	server := &Server{
		options: config,
		tokens:  tokens, scope: scope, authority: authority,
		routes: http.NewServeMux(), patterns: make(map[string]*nativeRoute),
	}
	server.Handle(http.MethodGet, "/api/v1/users/me", server.account)
	server.Handle(http.MethodPost, ownTokenPath, server.create)
	server.Handle(http.MethodDelete, ownTokenPath+"/{id}", func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		server.revoke(w, r, principal, r.PathValue("id"))
	})
	return server
}

// Handle registers an exact method on a native route during startup. The
// pattern uses method-free net/http syntax. GET does not also register HEAD.
func (s *Server) Handle(method, pattern string, handler AuthorizedHandler) {
	if method == "" || handler == nil || !strings.HasPrefix(pattern, prefix) {
		panic("invalid native API route")
	}
	route := s.patterns[pattern]
	if route == nil {
		route = &nativeRoute{handlers: make(map[string]AuthorizedHandler)}
		s.routes.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			handler := route.handlers[r.Method]
			if handler == nil {
				methodNotAllowed(w, strings.Join(route.methods, ", "))
				return
			}
			if prepareNativeBody(w, r) {
				principal := r.Context().Value(principalKey{}).(identity.Principal)
				if r.Method != http.MethodGet && r.Method != http.MethodHead {
					if s.options.WriteFence {
						WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service is in cutover write-fence mode.", nil)
						return
					}
					if s.options.CohortGate != nil && !s.options.CohortGate(principal.Token.OwnerID) {
						WriteError(w, r, http.StatusForbidden, "insufficient_scope", "Pilot cutover read-only for non-cohort actor.", nil)
						return
					}
				}
				handler(w, r, principal)
			}
		})
		s.patterns[pattern] = route
	}
	if route.handlers[method] != nil {
		panic("duplicate native API route")
	}
	route.methods = append(route.methods, method)
	route.handlers[method] = handler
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
	if !s.nativeMetadata(w, r) {
		return
	}
	if r.TLS == nil || r.Host != s.authority {
		WriteError(w, r, http.StatusBadRequest, "invalid_request", "Invalid request authority.", nil)
		return
	}
	value, ok := bearer(r)
	if !ok {
		unauthenticated(w)
		return
	}
	if s.tokens == nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	principal, err := s.tokens.Authenticate(r.Context(), value)
	switch {
	case errors.Is(err, identity.ErrUnauthenticated):
		unauthenticated(w) // SR-348-0 c:f2fcca51 c:5fc0bbd5
		return
	case errors.Is(err, identity.ErrAccountDisabled):
		WriteError(w, nil, http.StatusForbidden, "account_disabled", "Access denied.", nil) // SR-348-0 c:f2fcca51
		return
	case err != nil:
		WriteError(w, nil, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil) // SR-348-0 c:ab956601
		return
	}

	if s.options.Disabled {
		WriteError(w, r, http.StatusServiceUnavailable, "api_disabled", "API disabled.", nil)
		return
	}

	// Native errors use the same envelope on unregistered and noncanonical
	// paths. Suppress ServeMux's automatic redirect for a cleaned path.
	requestPath := r.URL.EscapedPath()
	_, pattern := s.routes.Handler(r)
	if s.patterns[pattern] == nil || path.Clean(requestPath) != strings.TrimSuffix(requestPath, "/") || pattern == requestPath+"/" {
		WriteError(w, r, http.StatusNotFound, "not_found", "Not found.", nil)
		return
	}
	s.routes.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
}

// prepareNativeBody bounds every registered handler, including handlers that
// don't otherwise consume a request body. Preserve accepted bytes for decoding.
func prepareNativeBody(w http.ResponseWriter, r *http.Request) bool {
	if r.ContentLength > maxNativeBytes {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return false
	}
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
	if err != nil || len(raw) > maxNativeBytes {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return false
	}
	body := r.Body
	r.Body = bufferedNativeBody{Reader: bytes.NewReader(raw), Closer: body}
	return true
}

type bufferedNativeBody struct {
	io.Reader
	io.Closer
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
	var raw []byte
	var err error
	if r.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(r.Body, maxNativeBytes+1))
	}
	if err != nil || len(raw) > maxNativeBytes {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
		return request, false
	}
	var body createBody
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(&struct{}{}) != io.EOF {
			WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid request body.", nil)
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
				WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid expires_at.", nil)
				return request, false
			}
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid expires_at.", nil) // SR-351-0 c:f0baf098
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
	if s.scope == nil {
		WriteError(w, nil, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return false
	}
	err := s.scope.Authorize(ctx, principal.Token, operation, projectID)
	switch {
	case err == nil:
		return true
	case errors.Is(err, projects.ErrUnavailable):
		WriteError(w, nil, http.StatusNotFound, "not_found", "Project not found.", nil)
	case errors.Is(err, identity.ErrInsufficientScope):
		insufficientScope(w)
	default:
		WriteError(w, nil, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
	}
	return false
}

func writeTokenError(w http.ResponseWriter, err error) {
	var invalid identity.InvalidTokenRequest
	switch {
	case errors.As(err, &invalid):
		WriteError(w, nil, http.StatusBadRequest, "validation_failed", invalid.Reason, nil)
	case errors.Is(err, identity.ErrInsufficientScope):
		insufficientScope(w) // SR-351-0 c:b067c685
	case errors.Is(err, identity.ErrAccountProtected):
		WriteError(w, nil, http.StatusForbidden, "account_protected", "User is protected.", nil) // SR-351-0 c:4cba73fc, SR-350-0 c:a02d36c7
	case errors.Is(err, identity.ErrAccountDisabled):
		WriteError(w, nil, http.StatusForbidden, "account_disabled", "Access denied.", nil)
	case errors.Is(err, identity.ErrTokenNotFound):
		WriteError(w, nil, http.StatusNotFound, "not_found", "Token doesn't exist.", nil) // SR-350-0 c:85773701
	default:
		WriteError(w, nil, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
	}
}

func unauthenticated(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	WriteError(w, nil, http.StatusUnauthorized, "unauthenticated", "Valid API token required.", nil)
}

func insufficientScope(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
	WriteError(w, nil, http.StatusForbidden, "insufficient_scope", "The token's scope does not allow this request.", nil)
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	WriteError(w, nil, http.StatusMethodNotAllowed, "method_not_allowed", "Method not allowed.", nil)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
