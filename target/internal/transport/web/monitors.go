package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"mantisbtmodern.local/pilot/internal/issues"
)

type MonitorStore interface {
	StartMonitoring(ctx context.Context, actor, targetActor, issueID string) error
	StopMonitoring(ctx context.Context, actor, targetActor, issueID string) error
	ListMonitors(ctx context.Context, actor, issueID string) ([]issues.IssueMonitor, error)
}

var monitorProofSigners = struct {
	sync.RWMutex
	m map[*Server]func(actor, session, verb, issueID, target string) string
}{
	m: make(map[*Server]func(actor, session, verb, issueID, target string) string),
}

func (s *Server) AttachMonitors(monitors MonitorStore) { s.monitors = monitors }

// AttachMonitorProof attaches an optional purpose-bound proof signer for monitor mutations.
func (s *Server) AttachMonitorProof(sign func(actor, session, verb, issueID, target string) string) {
	monitorProofSigners.Lock()
	defer monitorProofSigners.Unlock()
	if sign == nil {
		delete(monitorProofSigners.m, s)
		return
	}
	monitorProofSigners.m[s] = sign
}

func (s *Server) monitorProofSigner() func(actor, session, verb, issueID, target string) string {
	monitorProofSigners.RLock()
	defer monitorProofSigners.RUnlock()
	return monitorProofSigners.m[s]
}

func (s *Server) handleMonitorRoute(w http.ResponseWriter, r *http.Request) bool {
	if s.monitors == nil {
		return false
	}
	path := r.URL.EscapedPath()
	var issueID, targetFromPath string
	isAPIMonitor := false
	isCandidates := false
	for _, prefix := range []string{issueDetailPath, "/workspace/issues/"} {
		if !strings.HasPrefix(path, prefix) {
			continue
		}
		rest := strings.TrimPrefix(path, prefix)
		if id, ok := strings.CutSuffix(rest, "/monitors/candidates"); ok {
			issueID = id
			isCandidates = true
			break
		}
		if id, ok := strings.CutSuffix(rest, "/monitors"); ok {
			issueID = id
			break
		}
		if prefix == issueDetailPath {
			if idx := strings.Index(rest, "/monitors/"); idx > 0 {
				issueID = rest[:idx]
				targetFromPath = rest[idx+len("/monitors/"):]
				isAPIMonitor = true
				break
			}
		}
	}
	if issueID == "" || strings.Contains(issueID, "/") {
		return false
	}
	session := requestSession(r)
	actor, signedIn := s.sessions.Actor(session)
	if !signedIn {
		http.Error(w, "Sign in required.", http.StatusUnauthorized)
		return true
	}
	if isCandidates {
		if r.Method != http.MethodGet {
			return false
		}
		if _, err := s.monitors.ListMonitors(r.Context(), actor, issueID); err != nil {
			if errors.Is(err, issues.ErrMonitorForbidden) {
				http.Error(w, "Forbidden.", http.StatusForbidden)
			} else {
				http.Error(w, "Issue unavailable.", http.StatusNotFound)
			}
			return true
		}
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		profiles := s.sessions.EnabledProfiles()
		candidates := make([]issues.IssueMonitor, 0, min(len(profiles), 20))
		for id, p := range profiles {
			if q != "" &&
				!strings.Contains(strings.ToLower(p.Username), q) &&
				!strings.Contains(strings.ToLower(p.DisplayName), q) &&
				!strings.Contains(strings.ToLower(id), q) {
				continue
			}
			candidates = append(candidates, issues.IssueMonitor{
				ActorID:  id,
				Username: p.Username,
			})
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].Username != candidates[j].Username {
				return candidates[i].Username < candidates[j].Username
			}
			return candidates[i].ActorID < candidates[j].ActorID
		})
		if len(candidates) > 20 {
			candidates = candidates[:20]
		}
		writeWebJSON(w, http.StatusOK, map[string]any{"candidates": candidates})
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
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.origin {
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
			Proof  string `json:"proof"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "Invalid monitor payload.", http.StatusBadRequest)
			return true
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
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
		verb := "start"
		if r.Method == http.MethodDelete || body.Action == "stop" {
			verb = "stop"
		}
		if sign := s.monitorProofSigner(); sign != nil {
			vals := r.Header.Values("X-Monitor-Proof")
			if len(vals) > 1 {
				http.Error(w, "Invalid monitor proof.", http.StatusForbidden)
				return true
			}
			proof := body.Proof
			if len(vals) == 1 {
				proof = vals[0]
			}
			expected := sign(actor, session, verb, issueID, target)
			if expected == "" || !hmac.Equal([]byte(proof), []byte(expected)) {
				http.Error(w, "Invalid monitor proof.", http.StatusForbidden)
				return true
			}
		}
		if verb == "stop" {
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
