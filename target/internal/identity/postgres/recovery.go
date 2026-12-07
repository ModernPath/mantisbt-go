package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/identity"
)

// RecoveryStore implements identity.RecoveryStore and identity.VerifierStore against PostgreSQL.
// SR-376-0
type RecoveryStore struct {
	pool *pgxpool.Pool
}

func NewRecoveryStore(pool *pgxpool.Pool) *RecoveryStore {
	return &RecoveryStore{pool: pool}
}

func (s *RecoveryStore) LookupVerifier(ctx context.Context, actorID string) (string, bool, error) {
	var verifier *string
	err := s.pool.QueryRow(ctx,
		`SELECT password_verifier FROM account_recovery_profiles WHERE actor_id = $1`,
		actorID,
	).Scan(&verifier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if verifier == nil || *verifier == "" {
		return "", false, nil
	}
	return *verifier, true, nil
}

func (s *RecoveryStore) EnsureProfile(ctx context.Context, actorID, defaultEmail string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO account_recovery_profiles (actor_id, email)
		 VALUES ($1, $2)
		 ON CONFLICT (actor_id) DO NOTHING`,
		actorID, defaultEmail,
	)
	return err
}

func (s *RecoveryStore) ProfileByActor(ctx context.Context, actorID string) (identity.RecoveryProfile, bool, error) {
	var prof identity.RecoveryProfile
	var pending *string
	err := s.pool.QueryRow(ctx,
		`SELECT actor_id, email, pending_email FROM account_recovery_profiles WHERE actor_id = $1`,
		actorID,
	).Scan(&prof.ActorID, &prof.Email, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.RecoveryProfile{}, false, nil
	}
	if err != nil {
		return identity.RecoveryProfile{}, false, err
	}
	if pending != nil {
		prof.PendingEmail = *pending
	}
	return prof, true, nil
}

func (s *RecoveryStore) ActorByEmail(ctx context.Context, email string) (string, string, bool, error) {
	var actorID, canonical string
	err := s.pool.QueryRow(ctx,
		`SELECT actor_id, email FROM account_recovery_profiles WHERE LOWER(email) = LOWER($1)`,
		email,
	).Scan(&actorID, &canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return actorID, canonical, true, nil
}

func (s *RecoveryStore) CreateToken(ctx context.Context, tokenHash []byte, actorID, purpose, targetEmail string, expiresAt time.Time) error {
	var target *string
	if targetEmail != "" {
		target = &targetEmail
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO account_recovery_tokens (token_hash, actor_id, purpose, target_email, expires_at)
		 VALUES ($1, $2, $3, $4, $5)`,
		tokenHash, actorID, purpose, target, expiresAt,
	)
	return err
}

func (s *RecoveryStore) ConsumePasswordToken(ctx context.Context, tokenHash []byte, newVerifier string, now time.Time) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var actorID string
	err = tx.QueryRow(ctx,
		`UPDATE account_recovery_tokens
		 SET consumed_at = $2
		 WHERE token_hash = $1
		   AND purpose = $3
		   AND consumed_at IS NULL
		   AND expires_at > $2
		 RETURNING actor_id`,
		tokenHash, now, identity.RecoveryPurposePassword,
	).Scan(&actorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", identity.ErrTokenInvalid
	}
	if err != nil {
		return "", err
	}

	if _, err := tx.Exec(ctx,
		`UPDATE account_recovery_profiles
		 SET password_verifier = $2, updated_at = $3
		 WHERE actor_id = $1`,
		actorID, newVerifier, now,
	); err != nil {
		return "", err
	}

	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return actorID, nil
}

func (s *RecoveryStore) UpdatePassword(ctx context.Context, actorID, newVerifier string, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO account_recovery_profiles (actor_id, email, password_verifier, updated_at)
		 VALUES ($1, $1 || '@pilot.local', $2, $3)
		 ON CONFLICT (actor_id) DO UPDATE
		 SET password_verifier = EXCLUDED.password_verifier, updated_at = EXCLUDED.updated_at`,
		actorID, newVerifier, now,
	)
	return err
}

func (s *RecoveryStore) SetPendingEmail(ctx context.Context, actorID, pendingEmail string, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO account_recovery_profiles (actor_id, email, pending_email, updated_at)
		 VALUES ($1, $1 || '@pilot.local', $2, $3)
		 ON CONFLICT (actor_id) DO UPDATE
		 SET pending_email = EXCLUDED.pending_email, updated_at = EXCLUDED.updated_at`,
		actorID, pendingEmail, now,
	)
	return err
}
