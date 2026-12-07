// Package postgres stores Identity's personal API tokens in PostgreSQL.
package postgres

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/identity"
)

// TokenStore is the PostgreSQL api_tokens adapter. It stores only the
// SHA-256 digest of a token value (SR-351-0 c:40c9e9f8).
type TokenStore struct{ pool *pgxpool.Pool }

func NewTokenStore(pool *pgxpool.Pool) *TokenStore { return &TokenStore{pool: pool} }

const tokenColumns = `id::text, owner_id, name, project_ids::text[], operations, expires_at, created_at, last_used_at`

func (s *TokenStore) Insert(ctx context.Context, token identity.StoredToken) error {
	operations := make([]string, len(token.Scope.Operations))
	for i, operation := range token.Scope.Operations {
		operations[i] = string(operation)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO api_tokens
		(id, owner_id, name, digest, project_ids, operations, expires_at, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5::uuid[], $6::text[], $7, $8)`,
		token.ID, token.OwnerID, token.Name, token.Digest[:], token.Scope.Projects, operations, token.ExpiresAt, token.CreatedAt)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "api_tokens_owner_name" {
		return identity.ErrTokenNameTaken
	}
	return err
}

// List orders used tokens by latest use, then unused tokens by creation
// (legacy api_token_get_all; SR-349-0 c:416c1ae4).
func (s *TokenStore) List(ctx context.Context, owner string) ([]identity.Token, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+tokenColumns+` FROM api_tokens WHERE owner_id=$1
		ORDER BY last_used_at DESC NULLS LAST, created_at, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []identity.Token
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

func (s *TokenStore) Lookup(ctx context.Context, digest [sha256.Size]byte) (identity.Token, error) {
	token, err := scanToken(s.pool.QueryRow(ctx, `SELECT `+tokenColumns+` FROM api_tokens WHERE digest=$1`, digest[:]))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Token{}, identity.ErrTokenNotFound
	}
	return token, err
}

func (s *TokenStore) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE api_tokens SET last_used_at=$2 WHERE id=$1::uuid`, id, at)
	return err
}

// Delete removes the token only when the owner has it (SR-350-0 c:85773701).
func (s *TokenStore) Delete(ctx context.Context, owner, id string) (identity.Token, error) {
	token, err := scanToken(s.pool.QueryRow(ctx, `DELETE FROM api_tokens WHERE id=$1::uuid AND owner_id=$2
		RETURNING `+tokenColumns, id, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Token{}, identity.ErrTokenNotFound
	}
	return token, err
}

func scanToken(row pgx.Row) (identity.Token, error) {
	var token identity.Token
	var operations []string
	err := row.Scan(&token.ID, &token.OwnerID, &token.Name, &token.Scope.Projects, &operations,
		&token.ExpiresAt, &token.CreatedAt, &token.LastUsedAt)
	if err != nil {
		return identity.Token{}, err
	}
	for _, operation := range operations {
		token.Scope.Operations = append(token.Scope.Operations, identity.Operation(operation))
	}
	token.CreatedAt = token.CreatedAt.UTC()
	if token.ExpiresAt != nil {
		at := token.ExpiresAt.UTC()
		token.ExpiresAt = &at
	}
	if token.LastUsedAt != nil {
		at := token.LastUsedAt.UTC()
		token.LastUsedAt = &at
	}
	return token, nil
}
