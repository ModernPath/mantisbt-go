package web

import (
	"context"

	"mantisbtmodern.local/pilot/internal/identity"
)

const apiTokensPath = "/workspace/account/api-tokens"

// TokenSettings is Identity's token management used by the settings page.
type TokenSettings interface {
	Protected(owner string) bool
	Projects(ctx context.Context, owner string) ([]identity.ProjectRef, error)
	List(ctx context.Context, owner string) ([]identity.Token, error)
	Create(ctx context.Context, request identity.CreateRequest) (identity.Issued, error)
	Revoke(ctx context.Context, owner, id string) (identity.Token, error)
}

// AttachAPITokens enables the API token settings page.
func (s *Server) AttachAPITokens(tokens TokenSettings) { s.tokens = tokens }
