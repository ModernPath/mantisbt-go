package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

type ReminderStore interface {
	EnqueueReminder(ctx context.Context, actor, issueID string, recipients []string, body string) error
}

func (s *Server) AttachReminders(store ReminderStore) { s.reminders = store }

func (s *Server) handleReminderRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.reminders == nil || r.Method != http.MethodPost {
		return false
	}
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, issueDetailPath) || !strings.HasSuffix(path, "/reminders") {
		return false
	}
	issueID := strings.TrimSuffix(strings.TrimPrefix(path, issueDetailPath), "/reminders")
	if issueID == "" || strings.Contains(issueID, "/") {
		return false
	}
	actor, signedIn := s.sessions.Actor(requestSession(r))
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	if !s.allowMutation(w, actor) {
		return true
	}
	if r.Header.Get("Origin") != s.origin {
		http.Error(w, "Invalid origin.", http.StatusForbidden)
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var reqBody struct {
		Recipients []string `json:"recipients"`
		Body       string   `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		http.Error(w, "Invalid reminder payload.", http.StatusBadRequest)
		return true
	}
	if err := s.reminders.EnqueueReminder(r.Context(), actor, issueID, reqBody.Recipients, reqBody.Body); err != nil {
		switch {
		case errors.Is(err, issues.ErrReminderForbidden):
			http.Error(w, "Forbidden.", http.StatusForbidden)
		case errors.Is(err, issues.ErrInvalidReminder):
			http.Error(w, "Invalid reminder.", http.StatusBadRequest)
		case errors.Is(err, issues.ErrIssueUnavailable):
			http.Error(w, "Issue unavailable.", http.StatusNotFound)
		default:
			http.Error(w, "Reminder failed.", http.StatusInternalServerError)
		}
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}
