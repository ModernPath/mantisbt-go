package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	RecoveryPurposePassword = "password_recovery"
	RecoveryPurposeEmail    = "email_change"
	recoveryTokenLifetime   = 30 * time.Minute
)

var (
	ErrTokenInvalid = errors.New("recovery token is invalid or expired")
	ErrWeakPassword = errors.New("password must be 8 to 72 bytes")
	ErrInvalidEmail = errors.New("invalid email address")
)

// VerifierStore provides durable password verifier overrides for pilot accounts.
// SR-376-0
type VerifierStore interface {
	LookupVerifier(ctx context.Context, actorID string) (string, bool, error)
}

// RecoveryProfile represents an account's durable recovery email and pending email state.
// SR-376-0
type RecoveryProfile struct {
	ActorID      string
	Email        string
	PendingEmail string
}

// RecoveryNotification carries an out-of-band recovery or email-change token.
// SR-376-0 (Decision bd167bf8 Option A)
type RecoveryNotification struct {
	ActorID   string
	Recipient string
	Purpose   string
	Token     string
	ExpiresAt time.Time
}

// RecoveryNotifier dispatches recovery and email-verification tokens without coupling to SMTP.
// SR-376-0
type RecoveryNotifier interface {
	Notify(ctx context.Context, note RecoveryNotification) error
}

// RecoveryStore persists account recovery profiles, durable verifiers, and single-use tokens.
// SR-376-0
type RecoveryStore interface {
	VerifierStore
	EnsureProfile(ctx context.Context, actorID, defaultEmail string) error
	ProfileByActor(ctx context.Context, actorID string) (RecoveryProfile, bool, error)
	ActorByEmail(ctx context.Context, email string) (string, string, bool, error)
	CreateToken(ctx context.Context, tokenHash []byte, actorID, purpose, targetEmail string, expiresAt time.Time) error
	ConsumePasswordToken(ctx context.Context, tokenHash []byte, newVerifier string, now time.Time) (string, error)
	UpdatePassword(ctx context.Context, actorID, newVerifier string, now time.Time) error
	SetPendingEmail(ctx context.Context, actorID, pendingEmail string, now time.Time) error
}

// RecoveryService coordinates uniform recovery dispatch, single-use token consumption,
// and reauthenticated credential updates.
// SR-376-0
type RecoveryService struct {
	store    RecoveryStore
	notifier RecoveryNotifier
	sessions *Service
	now      func() time.Time
}

func NewRecoveryService(store RecoveryStore, notifier RecoveryNotifier, sessions *Service, now func() time.Time) *RecoveryService {
	if now == nil {
		now = time.Now
	}
	return &RecoveryService{
		store:    store,
		notifier: notifier,
		sessions: sessions,
		now:      now,
	}
}

// RequestRecovery issues a uniform acknowledgement regardless of whether email matches an account.
// SR-376-0
func (r *RecoveryService) RequestRecovery(ctx context.Context, rawEmail string) error {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		return nil
	}
	actorID, canonicalEmail, found, err := r.store.ActorByEmail(ctx, email)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	rawToken, tokenHash, err := generateRecoveryToken()
	if err != nil {
		return err
	}
	expiresAt := r.now().Add(recoveryTokenLifetime)
	if err := r.store.CreateToken(ctx, tokenHash, actorID, RecoveryPurposePassword, "", expiresAt); err != nil {
		return err
	}
	if r.notifier != nil {
		return r.notifier.Notify(ctx, RecoveryNotification{
			ActorID:   actorID,
			Recipient: canonicalEmail,
			Purpose:   RecoveryPurposePassword,
			Token:     rawToken,
			ExpiresAt: expiresAt,
		})
	}
	return nil
}

// ConsumeRecoveryToken validates a single-use expiring token, updates the durable verifier,
// and invalidates active sessions for the actor.
// SR-376-0
func (r *RecoveryService) ConsumeRecoveryToken(ctx context.Context, rawToken, newPassword string) error {
	if strings.TrimSpace(rawToken) == "" {
		return ErrTokenInvalid
	}
	verifier, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	actorID, err := r.store.ConsumePasswordToken(ctx, sum[:], verifier, r.now())
	if err != nil {
		return err
	}
	if r.sessions != nil {
		r.sessions.InvalidateActorSessions(actorID, "")
	}
	return nil
}

// Profile returns the actor's current and pending email state.
func (r *RecoveryService) Profile(ctx context.Context, actorID string) (RecoveryProfile, bool, error) {
	return r.store.ProfileByActor(ctx, actorID)
}

// UpdatePassword updates the actor's durable verifier and invalidates prior sessions.
// Caller must have already verified current password via ConfirmRecentProof.
// SR-376-0
func (r *RecoveryService) UpdatePassword(ctx context.Context, actorID, newPassword, currentSessionToken string) error {
	verifier, err := hashPassword(newPassword)
	if err != nil {
		return err
	}
	if err := r.store.UpdatePassword(ctx, actorID, verifier, r.now()); err != nil {
		return err
	}
	if r.sessions != nil {
		r.sessions.InvalidateActorSessions(actorID, currentSessionToken)
	}
	return nil
}

// RequestEmailChange records a pending email address and dispatches a verification token.
// Caller must have already verified current password via ConfirmRecentProof.
// SR-376-0
func (r *RecoveryService) RequestEmailChange(ctx context.Context, actorID, rawNewEmail string) error {
	email, err := normalizeEmail(rawNewEmail)
	if err != nil {
		return ErrInvalidEmail
	}
	if err := r.store.SetPendingEmail(ctx, actorID, email, r.now()); err != nil {
		return err
	}
	rawToken, tokenHash, err := generateRecoveryToken()
	if err != nil {
		return err
	}
	expiresAt := r.now().Add(recoveryTokenLifetime)
	if err := r.store.CreateToken(ctx, tokenHash, actorID, RecoveryPurposeEmail, email, expiresAt); err != nil {
		return err
	}
	if r.notifier != nil {
		return r.notifier.Notify(ctx, RecoveryNotification{
			ActorID:   actorID,
			Recipient: email,
			Purpose:   RecoveryPurposeEmail,
			Token:     rawToken,
			ExpiresAt: expiresAt,
		})
	}
	return nil
}

func normalizeEmail(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 254 {
		return "", ErrInvalidEmail
	}
	addr, err := mail.ParseAddress(trimmed)
	if err != nil || addr.Address != trimmed || !strings.Contains(trimmed, "@") {
		return "", ErrInvalidEmail
	}
	return strings.ToLower(trimmed), nil
}

func hashPassword(password string) (string, error) {
	if len(password) < 8 || len(password) > 72 {
		return "", ErrWeakPassword
	}
	hashed, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return "", err
	}
	return string(hashed), nil
}

func generateRecoveryToken() (string, []byte, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", nil, err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw[:])
	sum := sha256.Sum256([]byte(encoded))
	return encoded, sum[:], nil
}
