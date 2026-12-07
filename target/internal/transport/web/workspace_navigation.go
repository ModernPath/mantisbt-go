package web

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"slices"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	navigationCookie   = "__Secure-mantis_issue_navigation"
	navigationCapacity = 256
	navigationLifetime = 15 * time.Minute
)

type issueNavigation struct {
	// Identity serializes navigation operations and invalidation under its session lock.
	entries map[string]navigationEntry
}

type navigationEntry struct {
	session       identity.SessionBinding
	context       string
	ids           []string
	born, expires time.Time
}

func (n *issueNavigation) remove(binding identity.SessionBinding) {
	for key, entry := range n.entries {
		if entry.session == binding {
			delete(n.entries, key)
		}
	}
}

// SR-328-0: use only a freshly authorized page with an identical context and
// row order. Browser state grants no permission to see an issue.
func (n *issueNavigation) resolve(key string, binding identity.SessionBinding, canonical, issue string, ids []string, now time.Time) (previous, next string) {
	entry, found := n.entries[key]
	if !found || entry.session != binding || !now.Before(entry.expires) ||
		entry.context != canonical || !slices.Equal(entry.ids, ids) {
		return "", ""
	}
	index := slices.Index(ids, issue)
	if index < 0 {
		return "", ""
	}
	if index > 0 {
		previous = ids[index-1]
	}
	if index+1 < len(ids) {
		next = ids[index+1]
	}
	return previous, next
}

func (n *issueNavigation) save(binding identity.SessionBinding, canonical string, ids []string, now, sessionExpiry time.Time) (*http.Cookie, error) {
	if n.entries == nil {
		n.entries = make(map[string]navigationEntry)
	}
	var oldestKey string
	var oldestTime time.Time
	for key, entry := range n.entries {
		if !now.Before(entry.expires) {
			delete(n.entries, key)
			continue
		}
		if entry.session == binding && entry.context == canonical && slices.Equal(entry.ids, ids) {
			return navigationHeader(key, entry.expires), nil
		}
		if oldestKey == "" || entry.born.Before(oldestTime) {
			oldestKey, oldestTime = key, entry.born
		}
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	key := base64.RawURLEncoding.EncodeToString(secret[:])
	expires := now.Add(navigationLifetime)
	if sessionExpiry.Before(expires) {
		expires = sessionExpiry
	}
	if len(n.entries) >= navigationCapacity {
		delete(n.entries, oldestKey)
	}
	n.entries[key] = navigationEntry{binding, canonical, ids, now, expires}
	return navigationHeader(key, expires), nil
}

func navigationHeader(key string, expires time.Time) *http.Cookie {
	return &http.Cookie{Name: navigationCookie, Value: key, Path: workspacePath, Expires: expires.UTC(),
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

func navigationKey(r *http.Request) string {
	cookie, err := r.Cookie(navigationCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func orderedIssueIDs(rows []reporting.Row) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.ID
	}
	return ids
}
