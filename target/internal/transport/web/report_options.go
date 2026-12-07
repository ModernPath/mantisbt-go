package web

import (
	"encoding/json"
	"errors"
	"net/http"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
)

const reportOptionsPath = "/workspace/api/projects"

func (s *Server) AttachReportOptions(reader projects.ReportingReader) { s.reportOptions = reader }

// UR-269-0: authenticate raw options route variants before checking the ID.
func (s *Server) projectReportOptions(w http.ResponseWriter, r *http.Request, projectID string) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		writeOptionsError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !id.IsCanonical(projectID) || s.reportOptions == nil {
		writeOptionsError(w, http.StatusNotFound, "project_unavailable")
		return
	}
	options, err := s.reportOptions.ReportOptions(r.Context(), actor, projectID)
	if errors.Is(err, projects.ErrUnavailable) {
		writeOptionsError(w, http.StatusNotFound, "project_unavailable")
		return
	}
	if err != nil {
		writeOptionsError(w, http.StatusInternalServerError, "options_unavailable")
		return
	}
	_ = json.NewEncoder(w).Encode(struct {
		ProjectID  string              `json:"projectId"`
		Categories []projects.Category `json:"categories"`
	}{options.Project.ID, options.Categories})
}

func writeOptionsError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		Error string `json:"error"`
	}{code})
}
