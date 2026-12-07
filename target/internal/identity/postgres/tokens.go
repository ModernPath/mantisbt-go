// Package postgres stores Identity's personal API tokens in PostgreSQL.
package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/identity"
)

// TokenStore is the PostgreSQL api_tokens adapter.
type TokenStore struct{ pool *pgxpool.Pool }

func NewTokenStore(pool *pgxpool.Pool) *TokenStore { return &TokenStore{pool: pool} }

var errNotImplemented = errors.New("not implemented")

func (s *TokenStore) Insert(ctx context.Context, token identity.StoredToken) error {
	return errNotImplemented
}

func (s *TokenStore) List(ctx context.Context, owner string) ([]identity.Token, error) {
	return nil, errNotImplemented
}

func (s *TokenStore) Lookup(ctx context.Context, digest [sha256.Size]byte) (identity.Token, error) {
	return identity.Token{}, errNotImplemented
}

func (s *TokenStore) Touch(ctx context.Context, id string, at time.Time) error {
	return errNotImplemented
}

func (s *TokenStore) Delete(ctx context.Context, owner, id string) (identity.Token, error) {
	return identity.Token{}, errNotImplemented
}
