package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

// AttachProjectMembership wires the project membership and durable site-role service.
// SR-359-0
func (s *Server) AttachProjectMembership(svc projects.MembershipService) {
	s.projectMembership = svc
}

func (s *Server) handleProjectMembershipRoute(w http.ResponseWriter, r *http.Request, projectID string) {
	switch r.Method {
	case http.MethodGet:
		s.projectMembershipGet(w, r, projectID)
	case http.MethodPost:
		s.projectMembershipPost(w, r, projectID)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) projectMembershipGet(w http.ResponseWriter, r *http.Request, projectID string) {
	token, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	if s.projectMembership == nil {
		http.Error(w, "Project membership is unavailable.", http.StatusServiceUnavailable)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 || v > 100 {
			http.Error(w, "Invalid pagination parameters.", http.StatusBadRequest)
			return
		}
		limit = v
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			http.Error(w, "Invalid pagination parameters.", http.StatusBadRequest)
			return
		}
		offset = v
	}
	page, err := s.projectMembership.ListRoster(r.Context(), actorID, authority, projectID, limit, offset)
	if errors.Is(err, projects.ErrAdminProjectNotFound) {
		s.adminProjectNotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Project membership is unavailable.", http.StatusServiceUnavailable)
		return
	}
	var formProof string
	s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		formProof, _ = s.adminConfirm.issue(binding)
	})
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = projectMembersTmpl.Execute(w, struct {
		ProjectID string
		Page      projects.RosterPage
		FormProof string
	}{
		ProjectID: projectID,
		Page:      page,
		FormProof: formProof,
	})
}

func (s *Server) projectMembershipPost(w http.ResponseWriter, r *http.Request, projectID string) {
	token, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	body, ok := s.readForm(w, r)
	if !ok {
		return
	}
	values, err := url.ParseQuery(body)
	if err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	var validProof bool
	if !s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		validProof = s.adminConfirm.consume(values.Get("form_proof"), binding)
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	if !validProof {
		http.Error(w, "Invalid or expired form token.", http.StatusForbidden)
		return
	}
	if s.projectMembership == nil {
		http.Error(w, "Project membership is unavailable.", http.StatusServiceUnavailable)
		return
	}

	targetActor := strings.TrimSpace(values.Get("actor_id"))
	action := values.Get("action")
	switch action {
	case "grant":
		roleInt, err := strconv.Atoi(values.Get("role"))
		if err != nil {
			http.Error(w, "Invalid role.", http.StatusBadRequest)
			return
		}
		err = s.projectMembership.GrantMember(r.Context(), actorID, authority, projectID, targetActor, projects.Role(roleInt))
		switch {
		case err == nil:
			http.Redirect(w, r, adminProjectsPath+"/"+projectID+"/members", http.StatusSeeOther)
		case errors.Is(err, projects.ErrAdminProjectNotFound):
			s.adminProjectNotFound(w, r)
		case errors.Is(err, projects.ErrRoleCeiling):
			http.Error(w, "Target role exceeds your authority.", http.StatusForbidden)
		case errors.Is(err, projects.ErrUnknownActor):
			http.Error(w, "Unknown actor.", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "Project membership is unavailable.", http.StatusServiceUnavailable)
		}
	case "revoke":
		err = s.projectMembership.RevokeMember(r.Context(), actorID, authority, projectID, targetActor)
		switch {
		case err == nil:
			http.Redirect(w, r, adminProjectsPath+"/"+projectID+"/members", http.StatusSeeOther)
		case errors.Is(err, projects.ErrAdminProjectNotFound):
			s.adminProjectNotFound(w, r)
		default:
			http.Error(w, "Project membership is unavailable.", http.StatusServiceUnavailable)
		}
	default:
		http.Error(w, "Unsupported membership action.", http.StatusBadRequest)
	}
}

var projectMembersTmpl = template.Must(template.New("project-members").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Project Members</title></head>
<body>
<nav><a href="/workspace/admin/projects/{{.ProjectID}}">Project Settings</a></nav>
<h1>Project Members</h1>
<p>Total: {{.Page.Total}} (Limit {{.Page.Limit}}, Offset {{.Page.Offset}})</p>
<form method="post" action="/workspace/admin/projects/{{.ProjectID}}/members">
  <input type="hidden" name="form_proof" value="{{.FormProof}}">
  <input type="hidden" name="action" value="grant">
  <label for="actor_id">Actor ID</label><input id="actor_id" name="actor_id" type="text" required>
  <label for="role">Role</label>
  <select id="role" name="role">
    <option value="10">Viewer (10)</option>
    <option value="25">Reporter (25)</option>
    <option value="40">Updater (40)</option>
    <option value="55">Developer (55)</option>
    <option value="70">Manager (70)</option>
  </select>
  <button type="submit">Grant Role</button>
</form>
<table>
  <thead><tr><th>Actor</th><th>Effective Role</th><th>Source</th><th>Action</th></tr></thead>
  <tbody>
  {{range .Page.Entries}}
    <tr data-actor-id="{{.ActorID}}" data-role="{{.Role}}" data-source="{{.Source}}">
      <td>{{.ActorID}}</td>
      <td>{{.Role}}</td>
      <td>{{.Source}}</td>
      <td>
        {{if eq .Source "direct"}}
        <form method="post" action="/workspace/admin/projects/{{$.ProjectID}}/members">
          <input type="hidden" name="form_proof" value="{{$.FormProof}}">
          <input type="hidden" name="action" value="revoke">
          <input type="hidden" name="actor_id" value="{{.ActorID}}">
          <button type="submit">Revoke</button>
        </form>
        {{end}}
      </td>
    </tr>
  {{else}}
    <tr><td colspan="4">No members.</td></tr>
  {{end}}
  </tbody>
</table>
</body></html>`))
