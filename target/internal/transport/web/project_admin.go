package web

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

const (
	adminConfirmPath  = "/workspace/admin/confirm"
	adminProjectsPath = "/workspace/admin/projects"
)

type adminConfirmTokens struct {
	mu     sync.Mutex
	tokens map[string][sha256.Size]byte
}

func (a *adminConfirmTokens) issue(binding identity.SessionBinding) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tokens == nil {
		a.tokens = make(map[string][sha256.Size]byte)
	}
	a.tokens[token] = binding.Digest()
	return token, nil
}

func (a *adminConfirmTokens) consume(token string, binding identity.SessionBinding) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	owner, ok := a.tokens[token]
	if !ok || owner != binding.Digest() {
		return false
	}
	delete(a.tokens, token)
	return true
}

func (a *adminConfirmTokens) removeSession(binding identity.SessionBinding) {
	digest := binding.Digest()
	a.mu.Lock()
	defer a.mu.Unlock()
	for tok, owner := range a.tokens {
		if owner == digest {
			delete(a.tokens, tok)
		}
	}
}

// AttachProjectAdmin wires the Projects administration read service.
// SR-341-0
func (s *Server) AttachProjectAdmin(reader projects.GovernanceReader) {
	s.projectAdmin = reader
}

func (s *Server) handleAdminRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path == adminConfirmPath {
		switch r.Method {
		case http.MethodGet:
			s.adminConfirmGet(w, r)
		case http.MethodPost:
			s.adminConfirmPost(w, r)
		default:
			methodNotAllowed(w, "GET, POST")
		}
		return true
	}
	if path == adminProjectsPath {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return true
		}
		s.adminProjectsIndex(w, r)
		return true
	}
	if strings.HasPrefix(path, adminProjectsPath+"/") {
		rest := strings.TrimPrefix(path, adminProjectsPath+"/")
		if strings.HasSuffix(rest, "/members") {
			projectID := strings.TrimSuffix(rest, "/members")
			if projectID == "" || strings.Contains(projectID, "/") {
				s.adminProjectNotFound(w, r)
				return true
			}
			s.handleProjectMembershipRoute(w, r, projectID)
			return true
		}
		for _, kind := range []string{"categories", "versions", "fields"} {
			if strings.HasSuffix(rest, "/"+kind) {
				projectID := strings.TrimSuffix(rest, "/"+kind)
				if projectID == "" || strings.Contains(projectID, "/") {
					s.adminProjectNotFound(w, r)
					return true
				}
				s.handleProjectMetadataRoute(w, r, projectID, kind)
				return true
			}
		}
		if strings.HasSuffix(rest, "/workflow/effective") {
			projectID := strings.TrimSuffix(rest, "/workflow/effective")
			if projectID == "" || strings.Contains(projectID, "/") {
				s.adminProjectNotFound(w, r)
				return true
			}
			s.handleWorkflowAdminRoute(w, r, projectID, true)
			return true
		}
		if strings.HasSuffix(rest, "/workflow") {
			projectID := strings.TrimSuffix(rest, "/workflow")
			if projectID == "" || strings.Contains(projectID, "/") {
				s.adminProjectNotFound(w, r)
				return true
			}
			s.handleWorkflowAdminRoute(w, r, projectID, false)
			return true
		}
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return true
		}
		if rest == "" || strings.Contains(rest, "/") {
			s.adminProjectNotFound(w, r)
			return true
		}
		s.adminProjectDetail(w, r, rest)
		return true
	}
	return false
}

func (s *Server) requireAdminSession(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	token := requestSession(r)
	actorID, ok := s.sessions.Actor(token)
	if !ok {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return "", "", false
	}
	return token, actorID, true
}

func (s *Server) requireRecentAdminProof(w http.ResponseWriter, r *http.Request) (string, projects.SiteAuthority, bool) {
	token, actorID, ok := s.requireAdminSession(w, r)
	if !ok {
		return "", "", false
	}
	if !s.sessions.HasRecentProof(token) {
		http.Redirect(w, r, adminConfirmPath, http.StatusSeeOther)
		return "", "", false
	}
	role, _ := s.sessions.SiteRole(actorID)
	authority := projects.SiteAuthority(role)
	if s.projectMembership != nil {
		eff, err := s.projectMembership.EffectiveSiteAuthority(r.Context(), actorID, authority)
		if err != nil {
			http.Error(w, "Project administration is unavailable.", http.StatusServiceUnavailable)
			return "", "", false
		}
		authority = eff
	}
	return actorID, authority, true
}

func (s *Server) adminConfirmGet(w http.ResponseWriter, r *http.Request) {
	token, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	var formToken string
	var issueErr error
	if !s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		formToken, issueErr = s.adminConfirm.issue(binding)
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	if issueErr != nil {
		http.Error(w, "Service unavailable.", http.StatusServiceUnavailable)
		return
	}
	s.renderAdminConfirm(w, http.StatusOK, formToken, false)
}

func (s *Server) adminConfirmPost(w http.ResponseWriter, r *http.Request) {
	token, _, ok := s.requireAdminSession(w, r)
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
	formProof := values.Get("form_proof")
	var validProof bool
	if !s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		validProof = s.adminConfirm.consume(formProof, binding)
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	if !validProof {
		http.Error(w, "Invalid or expired confirmation token.", http.StatusForbidden)
		return
	}
	password := values.Get("password")
	if !s.sessions.ConfirmRecentProof(token, password) {
		var nextToken string
		s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
			nextToken, _ = s.adminConfirm.issue(binding)
		})
		s.renderAdminConfirm(w, http.StatusUnauthorized, nextToken, true)
		return
	}
	http.Redirect(w, r, adminProjectsPath, http.StatusSeeOther)
}

func parseAdminSort(query url.Values) (projects.AdminSortField, projects.AdminSortDir, bool) {
	sortField := projects.AdminSortName
	sortDir := projects.AdminSortAsc
	for key, vals := range query {
		switch key {
		case "sort":
			if len(vals) != 1 {
				return "", "", false
			}
			switch vals[0] {
			case "name":
				sortField = projects.AdminSortName
			case "status":
				sortField = projects.AdminSortStatus
			default:
				return "", "", false
			}
		case "dir":
			if len(vals) != 1 {
				return "", "", false
			}
			switch vals[0] {
			case "ASC":
				sortDir = projects.AdminSortAsc
			case "DESC":
				sortDir = projects.AdminSortDesc
			default:
				return "", "", false
			}
		default:
			return "", "", false
		}
	}
	return sortField, sortDir, true
}

func (s *Server) adminProjectsIndex(w http.ResponseWriter, r *http.Request) {
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "Invalid sort parameters.", http.StatusBadRequest)
		return
	}
	sortField, sortDir, valid := parseAdminSort(query)
	if !valid {
		http.Error(w, "Invalid sort parameters.", http.StatusBadRequest)
		return
	}
	if s.projectAdmin == nil {
		http.Error(w, "Project administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	rows, err := s.projectAdmin.ListManageable(r.Context(), actorID, authority, sortField, sortDir)
	if err != nil {
		http.Error(w, "Project administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = adminIndexTmpl.Execute(w, struct {
		Sort  string
		Dir   string
		Rows  []projects.AdminProject
		Indent func(int) string
	}{
		Sort: string(sortField),
		Dir:  string(sortDir),
		Rows: rows,
		Indent: func(depth int) string {
			if depth <= 0 {
				return ""
			}
			return strings.Repeat("» ", depth)
		},
	})
}

func (s *Server) adminProjectDetail(w http.ResponseWriter, r *http.Request, projectID string) {
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	if s.projectAdmin == nil {
		http.Error(w, "Project administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	project, err := s.projectAdmin.LookupManageable(r.Context(), actorID, authority, projectID)
	if errors.Is(err, projects.ErrAdminProjectNotFound) {
		s.adminProjectNotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Project administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = adminDetailTmpl.Execute(w, project)
}

func (s *Server) adminProjectNotFound(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "Project not found.", http.StatusNotFound)
}

func (s *Server) renderAdminConfirm(w http.ResponseWriter, status int, formProof string, failed bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = adminConfirmTmpl.Execute(w, struct {
		FormProof string
		Failed    bool
	}{
		FormProof: formProof,
		Failed:    failed,
	})
}

var adminConfirmTmpl = template.Must(template.New("admin-confirm").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Confirm Administration Access</title></head>
<body>
<h1>Confirm administration access</h1>
{{if .Failed}}<p role="alert">Invalid credentials. Please confirm your current password.</p>{{end}}
<form method="post" action="/workspace/admin/confirm">
  <input type="hidden" name="form_proof" value="{{.FormProof}}">
  <label for="password">Password</label>
  <input id="password" name="password" type="password" autocomplete="current-password" required>
  <button type="submit">Confirm</button>
</form>
</body></html>`))

var adminIndexTmpl = template.Must(template.New("admin-index").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Manage Projects</title></head>
<body>
<nav><a href="/workspace">Workspace</a></nav>
<h1>Manage Projects</h1>
<p>Sort:
  <a href="/workspace/admin/projects?sort=name&dir=ASC">Name ASC</a>
  <a href="/workspace/admin/projects?sort=name&dir=DESC">Name DESC</a>
  <a href="/workspace/admin/projects?sort=status&dir=ASC">Status ASC</a>
  <a href="/workspace/admin/projects?sort=status&dir=DESC">Status DESC</a>
</p>
<table>
  <thead><tr><th>Name</th><th>Status</th><th>Enabled</th><th>Visibility</th><th>Settings</th></tr></thead>
  <tbody>
  {{range .Rows}}
    <tr data-project-id="{{.ID}}" data-depth="{{.Depth}}">
      <td>{{call $.Indent .Depth}}{{.Name}}</td>
      <td>{{.Status}}</td>
      <td>{{if .Enabled}}enabled{{else}}disabled{{end}}</td>
      <td>{{if .IsPublic}}public{{else}}private{{end}}</td>
      <td><a href="/workspace/admin/projects/{{.ID}}">Open settings</a></td>
    </tr>
  {{else}}
    <tr><td colspan="5">No manageable projects.</td></tr>
  {{end}}
  </tbody>
</table>
</body></html>`))

var adminDetailTmpl = template.Must(template.New("admin-detail").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Project Settings</title></head>
<body>
<nav><a href="/workspace/admin/projects">Manage Projects</a></nav>
<h1>Project Settings (Read-Only)</h1>
<dl data-project-id="{{.ID}}">
  <dt>Name</dt><dd>{{.Name}}</dd>
  <dt>Status</dt><dd>{{.Status}}</dd>
  <dt>Enabled</dt><dd>{{if .Enabled}}enabled{{else}}disabled{{end}}</dd>
  <dt>Visibility</dt><dd>{{if .IsPublic}}public{{else}}private{{end}}</dd>
</dl>
</body></html>`))
