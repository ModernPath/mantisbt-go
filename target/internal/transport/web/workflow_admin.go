package web

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

// AttachWorkflowAdmin wires the canonical Issues workflow policy service.
// SR-372-0 / SR-373-0
func (s *Server) AttachWorkflowAdmin(svc issues.WorkflowService) {
	s.workflowAdmin = svc
}

func (s *Server) handleWorkflowAdminRoute(w http.ResponseWriter, r *http.Request, projectID string, effectiveOnly bool) {
	if effectiveOnly {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		s.workflowEffectiveGet(w, r, projectID)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.workflowEffectiveGet(w, r, projectID)
	case http.MethodPost:
		s.workflowPolicyPost(w, r, projectID)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) workflowEffectiveGet(w http.ResponseWriter, r *http.Request, projectID string) {
	token, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	if s.projectAdmin == nil || s.workflowAdmin == nil {
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	if _, err := s.projectAdmin.LookupManageable(r.Context(), actorID, authority, projectID); err != nil {
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return
		}
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	eff, err := s.workflowAdmin.ReadEffective(r.Context(), projectID)
	if err != nil {
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	var formProof string
	s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		formProof, _ = s.adminConfirm.issue(binding)
	})
	transitionsBytes, _ := json.Marshal(eff.Policy.Transitions)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = workflowTmpl.Execute(w, struct {
		ProjectID       string
		Effective       issues.EffectiveWorkflow
		FormProof       string
		TransitionsJSON string
	}{ProjectID: projectID, Effective: eff, FormProof: formProof, TransitionsJSON: string(transitionsBytes)})
}

func (s *Server) workflowPolicyPost(w http.ResponseWriter, r *http.Request, projectID string) {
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
	if s.projectAdmin == nil || s.workflowAdmin == nil {
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	if _, err := s.projectAdmin.LookupManageable(r.Context(), actorID, authority, projectID); err != nil {
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return
		}
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}

	if values.Get("action") == "restore" {
		if err := s.workflowAdmin.RestoreDefault(r.Context(), projectID); err != nil {
			http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
			return
		}
		http.Redirect(w, r, adminProjectsPath+"/"+projectID+"/workflow/effective", http.StatusSeeOther)
		return
	}

	up, err1 := strconv.Atoi(values.Get("update_threshold"))
	res, err2 := strconv.Atoi(values.Get("resolve_threshold"))
	cls, err3 := strconv.Atoi(values.Get("close_threshold"))
	var transitions map[string][]string
	if err := json.Unmarshal([]byte(values.Get("transitions")), &transitions); err != nil || err1 != nil || err2 != nil || err3 != nil {
		http.Error(w, "Invalid workflow policy.", http.StatusUnprocessableEntity)
		return
	}
	policy := issues.WorkflowPolicy{
		Transitions:      transitions,
		UpdateThreshold:  int16(up),
		ResolveThreshold: int16(res),
		CloseThreshold:   int16(cls),
	}
	if err := s.workflowAdmin.UpdatePolicy(r.Context(), projectID, policy); err != nil {
		if errors.Is(err, issues.ErrWorkflowInvalid) {
			http.Error(w, "Invalid workflow policy.", http.StatusUnprocessableEntity)
			return
		}
		http.Error(w, "Workflow administration is unavailable.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, adminProjectsPath+"/"+projectID+"/workflow/effective", http.StatusSeeOther)
}

var workflowTmpl = template.Must(template.New("workflow-admin").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Workflow Policy</title></head>
<body>
<h1>Effective Workflow Policy</h1>
<p data-provenance="{{.Effective.Provenance}}">Provenance: {{.Effective.Provenance}}</p>
<p>Update threshold: {{.Effective.Policy.UpdateThreshold}}, Resolve threshold: {{.Effective.Policy.ResolveThreshold}}, Close threshold: {{.Effective.Policy.CloseThreshold}}</p>
<h2>Transitions</h2>
<ul>{{range $from, $tos := .Effective.Policy.Transitions}}<li data-transition-from="{{$from}}">{{$from}}:{{range $tos}} {{.}}{{end}}</li>{{end}}</ul>
{{if .FormProof}}
<form method="post" action="/workspace/admin/projects/{{.ProjectID}}/workflow">
<input type="hidden" name="form_proof" value="{{.FormProof}}">
<input type="hidden" name="action" value="update">
<input type="hidden" name="transitions" value="{{.TransitionsJSON}}">
<label>Update threshold <input name="update_threshold" type="number" value="{{.Effective.Policy.UpdateThreshold}}"></label>
<label>Resolve threshold <input name="resolve_threshold" type="number" value="{{.Effective.Policy.ResolveThreshold}}"></label>
<label>Close threshold <input name="close_threshold" type="number" value="{{.Effective.Policy.CloseThreshold}}"></label>
<button type="submit">Save workflow</button>
</form>
<form method="post" action="/workspace/admin/projects/{{.ProjectID}}/workflow">
<input type="hidden" name="form_proof" value="{{.FormProof}}">
<input type="hidden" name="action" value="restore">
<button type="submit">Restore defaults</button>
</form>
{{end}}
</body></html>`))
