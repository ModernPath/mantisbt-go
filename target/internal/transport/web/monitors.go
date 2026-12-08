package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
	var issueID, targetFromPath string
	isAPIMonitor := false
	if strings.HasPrefix(path, issueDetailPath) && strings.HasSuffix(path, "/monitors") {
		issueID = strings.TrimSuffix(strings.TrimPrefix(path, issueDetailPath), "/monitors")
	} else if strings.HasPrefix(path, "/workspace/api/issues/") {
		rest := strings.TrimPrefix(path, "/workspace/api/issues/")
		if idx := strings.Index(rest, "/monitors/"); idx > 0 {
			issueID = rest[:idx]
			targetFromPath = rest[idx+len("/monitors/"):]
			isAPIMonitor = true
		}
	}
	if issueID == "" {
		return false
	}
	actor, signedIn := s.sessions.Actor(requestSession(r))
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	if r.Method == http.MethodGet && !isAPIMonitor {
		list, err := s.monitors.ListMonitors(r.Context(), actor, issueID)
		if err != nil {
			http.Error(w, "Issue unavailable.", http.StatusNotFound)
			return true
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"monitors": list})
		return true
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		if !s.allowMutation(w, actor) {
			return true
		}
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return true
		}
		if isAPIMonitor {
			unescaped, err := url.PathUnescape(targetFromPath)
			if err != nil || unescaped == "" || strings.Contains(unescaped, "/") {
				http.Error(w, "Invalid monitor target.", http.StatusBadRequest)
				return true
			}
			targetFromPath = unescaped
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		var body struct {
			Target string `json:"target"`
			Action string `json:"action"`
		}
		if r.ContentLength != 0 {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "Invalid monitor payload.", http.StatusBadRequest)
				return true
			}
		}
		target := body.Target
		if targetFromPath != "" {
			target = targetFromPath
		}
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
