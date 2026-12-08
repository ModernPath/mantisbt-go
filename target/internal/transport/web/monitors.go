package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

type MonitorStore interface {
	StartMonitoring(ctx context.Context, actor, targetActor, issueID string) error
	StopMonitoring(ctx context.Context, actor, targetActor, issueID string) error
	ListMonitors(ctx context.Context, actor, issueID string) ([]issues.IssueMonitor, error)
}

func (s *Server) AttachMonitors(monitors MonitorStore) { s.monitors = monitors }

func (s *Server) handleMonitorRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.monitors == nil {
		return false
	}
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, issueDetailPath) || !strings.HasSuffix(path, "/monitors") {
		return false
	}
	issueID := strings.TrimSuffix(strings.TrimPrefix(path, issueDetailPath), "/monitors")
	actor, signedIn := s.sessions.Actor(requestSession(r))
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	if r.Method == http.MethodGet {
		list, err := s.monitors.ListMonitors(r.Context(), actor, issueID)
		if err != nil {
			http.Error(w, "Issue unavailable.", http.StatusNotFound)
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"monitors": list})
		return true
	}
	if r.Method == http.MethodPost || r.Method == http.MethodDelete {
		if !s.allowMutation(w, actor) {
			return true
		}
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return true
		}
		var body struct {
			Target string `json:"target"`
			Action string `json:"action"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		target := body.Target
		if target == "" {
			target = actor
		}
		var err error
		if r.Method == http.MethodDelete || body.Action == "stop" {
			err = s.monitors.StopMonitoring(r.Context(), actor, target, issueID)
		} else {
			err = s.monitors.StartMonitoring(r.Context(), actor, target, issueID)
		}
		if err != nil {
			if errors.Is(err, issues.ErrMonitorForbidden) {
				http.Error(w, "Forbidden.", http.StatusForbidden)
			} else {
				http.Error(w, "Issue unavailable.", http.StatusNotFound)
			}
			return true
		}
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}
