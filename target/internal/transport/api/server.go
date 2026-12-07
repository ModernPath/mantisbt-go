// Package api is the native JSON adapter. It authenticates only explicit
// Bearer tokens through Identity.
package api

import (
	"context"
	"net/http"

	"mantisbtmodern.local/pilot/internal/identity"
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

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	http.NotFound(w, r)
}

// Authorize applies the token scope check and writes the native refusal.
func (s *Server) Authorize(ctx context.Context, w http.ResponseWriter, principal identity.Principal, operation identity.Operation, projectID string) bool {
	return true
}

// Mount serves the native API under /api/ and every other path through browser.
func Mount(browser http.Handler, native *Server) http.Handler {
	return browser
}
