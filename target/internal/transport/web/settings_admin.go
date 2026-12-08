package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

const (
	adminSettingsPath          = "/workspace/admin/settings"
	adminSettingsReportingPath = "/workspace/admin/settings/reporting"
)

// AttachScopedSettings wires allowlisted scoped settings inspection and Reporting overrides.
// SR-374-0 / SR-375-0
func (s *Server) AttachScopedSettings(svc app.ScopedSettingsService) {
	s.scopedSettings = svc
}

func (s *Server) authorizeSettingsScope(w http.ResponseWriter, r *http.Request, actorID string, auth projects.SiteAuthority, scope string) bool {
	if scope == "" {
		if auth != projects.SiteAuthorityAdministrator {
			http.Error(w, "Site administrator access required.", http.StatusForbidden)
			return false
		}
		return true
	}
	if s.projectAdmin == nil {
		http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
		return false
	}
	if _, err := s.projectAdmin.LookupManageable(r.Context(), actorID, auth, scope); err != nil {
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return false
		}
		http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (s *Server) handleSettingsAdminRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != adminSettingsPath && path != adminSettingsReportingPath {
		return false
	}
	if path == adminSettingsPath {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return true
		}
		actorID, auth, ok := s.requireRecentAdminProof(w, r)
		if !ok {
			return true
		}
		scope := strings.TrimSpace(r.URL.Query().Get("project"))
		if !s.authorizeSettingsScope(w, r, actorID, auth, scope) {
			return true
		}
		if s.scopedSettings == nil {
			http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
			return true
		}
		settings, err := s.scopedSettings.ListEffective(r.Context(), scope)
		if err != nil {
			http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
			return true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = settingsIndexTmpl.Execute(w, struct {
			Scope    string
			Settings []app.ScopedSetting
		}{Scope: scope, Settings: settings})
		return true
	}

	// /workspace/admin/settings/reporting
	switch r.Method {
	case http.MethodGet:
		token, _, ok := s.requireAdminSession(w, r)
		if !ok {
			return true
		}
		actorID, auth, ok := s.requireRecentAdminProof(w, r)
		if !ok {
			return true
		}
		scope := strings.TrimSpace(r.URL.Query().Get("project"))
		if !s.authorizeSettingsScope(w, r, actorID, auth, scope) {
			return true
		}
		var formProof string
		s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
			formProof, _ = s.adminConfirm.issue(binding)
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = settingsReportingTmpl.Execute(w, struct {
			Scope     string
			FormProof string
		}{Scope: scope, FormProof: formProof})
	case http.MethodPost:
		token, _, ok := s.requireAdminSession(w, r)
		if !ok {
			return true
		}
		actorID, auth, ok := s.requireRecentAdminProof(w, r)
		if !ok {
			return true
		}
		body, ok := s.readForm(w, r)
		if !ok {
			return true
		}
		values, err := url.ParseQuery(body)
		if err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return true
		}
		var validProof bool
		if !s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
			validProof = s.adminConfirm.consume(values.Get("form_proof"), binding)
		}) {
			http.Error(w, "Authentication required.", http.StatusUnauthorized)
			return true
		}
		if !validProof {
			http.Error(w, "Invalid or expired form token.", http.StatusForbidden)
			return true
		}
		scope := strings.TrimSpace(values.Get("project"))
		if !s.authorizeSettingsScope(w, r, actorID, auth, scope) {
			return true
		}
		if s.scopedSettings == nil {
			http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
			return true
		}
		if values.Get("action") == "restore" {
			if err := s.scopedSettings.RestoreReportingPageSize(r.Context(), scope); err != nil {
				http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
				return true
			}
			http.Redirect(w, r, adminSettingsPath+"?project="+url.QueryEscape(scope), http.StatusSeeOther)
			return true
		}
		ps, err := strconv.Atoi(values.Get("page_size"))
		if err != nil {
			http.Error(w, "Invalid page size.", http.StatusUnprocessableEntity)
			return true
		}
		if err := s.scopedSettings.UpdateReportingPageSize(r.Context(), scope, ps); err != nil {
			if errors.Is(err, app.ErrInvalidPageSize) {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return true
			}
			http.Error(w, "Settings unavailable.", http.StatusServiceUnavailable)
			return true
		}
		http.Redirect(w, r, adminSettingsPath+"?project="+url.QueryEscape(scope), http.StatusSeeOther)
	default:
		methodNotAllowed(w, "GET, POST")
	}
	return true
}

var settingsIndexTmpl = template.Must(template.New("settings-index").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Scoped Settings</title></head>
<body><h1>Effective Scoped Settings</h1>
<table><thead><tr><th>Key</th><th>Value</th><th>Provenance</th></tr></thead>
<tbody>{{range .Settings}}<tr data-key="{{.Key}}" data-provenance="{{.Provenance}}"><td>{{.Key}}</td><td>{{.Value}}</td><td>{{.Provenance}}</td></tr>{{end}}</tbody>
</table></body></html>`))

var settingsReportingTmpl = template.Must(template.New("settings-reporting").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Reporting Settings</title></head>
<body><h1>Reporting Page Size</h1>
<form method="post" action="/workspace/admin/settings/reporting">
  <input type="hidden" name="form_proof" value="{{.FormProof}}">
  <input type="hidden" name="project" value="{{.Scope}}">
  <input type="number" name="page_size" min="1" max="200" required>
  <button type="submit">Save</button>
</form>
<form method="post" action="/workspace/admin/settings/reporting">
  <input type="hidden" name="form_proof" value="{{.FormProof}}">
  <input type="hidden" name="project" value="{{.Scope}}">
  <input type="hidden" name="action" value="restore">
  <button type="submit">Restore default</button>
</form>
</body></html>`))
