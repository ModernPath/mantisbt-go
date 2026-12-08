package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mantisbtmodern.local/pilot/internal/identity"
)

// PreferenceStore implements identity.PreferenceStore against PostgreSQL.
// SR-377-0
type PreferenceStore struct {
	pool *pgxpool.Pool
}

func NewPreferenceStore(pool *pgxpool.Pool) *PreferenceStore {
	return &PreferenceStore{pool: pool}
}

func (s *PreferenceStore) Get(ctx context.Context, actorID string) (identity.AccountPreferences, bool, error) {
	var prefs identity.AccountPreferences
	err := s.pool.QueryRow(ctx,
		`SELECT timezone, language, redirect_delay FROM actor_preferences WHERE actor_id = $1`,
		actorID,
	).Scan(&prefs.Timezone, &prefs.Language, &prefs.RedirectDelay)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.AccountPreferences{}, false, nil
	}
	if err != nil {
		return identity.AccountPreferences{}, false, err
	}
	return prefs, true, nil
}

func (s *PreferenceStore) Upsert(ctx context.Context, actorID string, prefs identity.AccountPreferences, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO actor_preferences (actor_id, timezone, language, redirect_delay, updated_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (actor_id) DO UPDATE
		 SET timezone = EXCLUDED.timezone,
		     language = EXCLUDED.language,
		     redirect_delay = EXCLUDED.redirect_delay,
		     updated_at = EXCLUDED.updated_at`,
		actorID, prefs.Timezone, prefs.Language, prefs.RedirectDelay, now,
	)
	return err
}

func (s *PreferenceStore) Reset(ctx context.Context, actorID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM actor_preferences WHERE actor_id = $1`, actorID)
	return err
}
