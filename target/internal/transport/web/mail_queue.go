package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"mantisbtmodern.local/pilot/internal/operations"
)

const (
	mailQueuePath = "/workspace/admin/mail-queue"
	mailTestPath  = "/workspace/admin/mail-test"
)

type MailQueueStore interface {
	ProcessPending(ctx context.Context, limit int) (int, int, error)
	SendTestEmail(ctx context.Context, actor, to string) error
	QueueStats(ctx context.Context, actor string) (int, int, int, error)
}

func (s *Server) AttachMailQueue(store MailQueueStore) { s.mailQueue = store }

func (s *Server) handleMailQueueRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.mailQueue == nil {
		return false
	}
	path := r.URL.EscapedPath()
	switch {
	case path == mailQueuePath && r.Method == http.MethodGet:
		actor, signedIn := s.sessions.Actor(requestSession(r))
		if !signedIn {
			http.Error(w, "Sign in required.", http.StatusUnauthorized)
			return true
		}
		pending, sent, failed, err := s.mailQueue.QueueStats(r.Context(), actor)
		if err != nil {
			if errors.Is(err, operations.ErrForbidden) {
				http.Error(w, "Forbidden.", http.StatusForbidden)
			} else {
				http.Error(w, "Mail queue unavailable.", http.StatusInternalServerError)
			}
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]int{
			"pending": pending,
			"sent":    sent,
			"failed":  failed,
		})
		return true

	case path == mailTestPath && r.Method == http.MethodPost:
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
		var body struct {
			To string `json:"to"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "Invalid mail test payload.", http.StatusBadRequest)
			return true
		}
		if err := s.mailQueue.SendTestEmail(r.Context(), actor, body.To); err != nil {
			switch {
			case errors.Is(err, operations.ErrInvalidEmail):
				http.Error(w, "Invalid email address.", http.StatusBadRequest)
			case errors.Is(err, operations.ErrForbidden):
				http.Error(w, "Forbidden.", http.StatusForbidden)
			default:
				http.Error(w, "Mail test failed.", http.StatusInternalServerError)
			}
			return true
		}
		w.WriteHeader(http.StatusNoContent)
		return true

	default:
		return false
	}
}
