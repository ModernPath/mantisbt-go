package identity

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultTimezone      = "UTC"
	DefaultLanguage      = "english"
	DefaultRedirectDelay = 2
)

var (
	ErrInvalidPreference = errors.New("invalid account preference")

	AllowedTimezones = []string{
		"UTC",
		"America/New_York",
		"Europe/London",
		"Europe/Helsinki",
		"Asia/Tokyo",
	}

	AllowedLanguages = []string{
		"english",
		"french",
		"german",
		"spanish",
		"finnish",
	}
)

// AccountPreferences holds allowlisted per-actor display and navigation preferences.
// SR-377-0
type AccountPreferences struct {
	Timezone      string
	Language      string
	RedirectDelay int
}

func DefaultAccountPreferences() AccountPreferences {
	return AccountPreferences{
		Timezone:      DefaultTimezone,
		Language:      DefaultLanguage,
		RedirectDelay: DefaultRedirectDelay,
	}
}

// PreferenceStore persists actor_id-scoped account preferences.
// SR-377-0
type PreferenceStore interface {
	Get(ctx context.Context, actorID string) (AccountPreferences, bool, error)
	Upsert(ctx context.Context, actorID string, prefs AccountPreferences, now time.Time) error
	Reset(ctx context.Context, actorID string) error
}

// PreferenceService validates allowlisted preferences and delegates persistence to PreferenceStore.
// SR-377-0
type PreferenceService struct {
	store PreferenceStore
	now   func() time.Time
}

func NewPreferenceService(store PreferenceStore, now func() time.Time) *PreferenceService {
	if now == nil {
		now = time.Now
	}
	return &PreferenceService{store: store, now: now}
}

func (p *PreferenceService) Load(ctx context.Context, actorID string) (AccountPreferences, error) {
	prefs, found, err := p.store.Get(ctx, actorID)
	if err != nil {
		return AccountPreferences{}, err
	}
	if !found {
		return DefaultAccountPreferences(), nil
	}
	return prefs, nil
}

func (p *PreferenceService) Save(ctx context.Context, actorID, timezone, language, rawDelay string) (AccountPreferences, error) {
	prefs, err := ValidatePreferences(timezone, language, rawDelay)
	if err != nil {
		return AccountPreferences{}, err
	}
	if err := p.store.Upsert(ctx, actorID, prefs, p.now()); err != nil {
		return AccountPreferences{}, err
	}
	return prefs, nil
}

func (p *PreferenceService) Reset(ctx context.Context, actorID string) (AccountPreferences, error) {
	if err := p.store.Reset(ctx, actorID); err != nil {
		return AccountPreferences{}, err
	}
	return DefaultAccountPreferences(), nil
}

func ValidatePreferences(timezone, language, rawDelay string) (AccountPreferences, error) {
	tz := strings.TrimSpace(timezone)
	if len(tz) == 0 || len(tz) > 64 || !containsString(AllowedTimezones, tz) {
		return AccountPreferences{}, ErrInvalidPreference
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return AccountPreferences{}, ErrInvalidPreference
	}
	lang := strings.TrimSpace(language)
	if len(lang) == 0 || len(lang) > 32 || !containsString(AllowedLanguages, lang) {
		return AccountPreferences{}, ErrInvalidPreference
	}
	delayStr := strings.TrimSpace(rawDelay)
	delay, err := strconv.Atoi(delayStr)
	if err != nil || strconv.Itoa(delay) != delayStr || delay < 0 || delay > 30 {
		return AccountPreferences{}, ErrInvalidPreference
	}
	return AccountPreferences{
		Timezone:      tz,
		Language:      lang,
		RedirectDelay: delay,
	}, nil
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
