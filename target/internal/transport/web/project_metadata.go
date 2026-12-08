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

// AttachProjectMetadata wires categories, versions, and custom-field management.
// SR-370-0
func (s *Server) AttachProjectMetadata(svc projects.MetadataService) {
	s.projectMetadata = svc
}

func (s *Server) handleProjectMetadataRoute(w http.ResponseWriter, r *http.Request, projectID, kind string) {
	switch r.Method {
	case http.MethodGet:
		s.projectMetadataGet(w, r, projectID, kind)
	case http.MethodPost:
		s.projectMetadataPost(w, r, projectID, kind)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) projectMetadataGet(w http.ResponseWriter, r *http.Request, projectID, kind string) {
	token, _, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return
	}
	if s.projectMetadata == nil {
		http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
		return
	}
	limit, offset := 50, 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 || v > 100 {
			http.Error(w, "Invalid pagination.", http.StatusBadRequest)
			return
		}
		limit = v
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			http.Error(w, "Invalid pagination.", http.StatusBadRequest)
			return
		}
		offset = v
	}

	var formProof string
	s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		formProof, _ = s.adminConfirm.issue(binding)
	})

	switch kind {
	case "categories":
		items, err := s.projectMetadata.ListCategories(r.Context(), actorID, authority, projectID, limit, offset)
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = metadataListTmpl.Execute(w, map[string]any{"Title": "Categories", "ProjectID": projectID, "Kind": kind, "FormProof": formProof, "Categories": items})
	case "versions":
		items, err := s.projectMetadata.ListVersions(r.Context(), actorID, authority, projectID, limit, offset)
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = metadataListTmpl.Execute(w, map[string]any{"Title": "Versions", "ProjectID": projectID, "Kind": kind, "FormProof": formProof, "Versions": items})
	case "fields":
		items, err := s.projectMetadata.ListProjectFields(r.Context(), actorID, authority, projectID, limit, offset)
		if errors.Is(err, projects.ErrAdminProjectNotFound) {
			s.adminProjectNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = metadataListTmpl.Execute(w, map[string]any{"Title": "Custom Fields", "ProjectID": projectID, "Kind": kind, "FormProof": formProof, "Fields": items})
	}
}

func (s *Server) projectMetadataPost(w http.ResponseWriter, r *http.Request, projectID, kind string) {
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
	if s.projectMetadata == nil {
		http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
		return
	}

	action := values.Get("action")
	switch kind {
	case "categories":
		switch action {
		case "retire":
			err = s.projectMetadata.RetireCategory(r.Context(), actorID, authority, projectID, values.Get("id"))
		case "rename":
			err = s.projectMetadata.RenameCategory(r.Context(), actorID, authority, projectID, values.Get("id"), values.Get("name"))
		default:
			_, err = s.projectMetadata.CreateCategory(r.Context(), actorID, authority, projectID, values.Get("name"))
		}
	case "versions":
		switch action {
		case "retire":
			err = s.projectMetadata.RetireVersion(r.Context(), actorID, authority, projectID, values.Get("id"))
		case "rename":
			err = s.projectMetadata.RenameVersion(r.Context(), actorID, authority, projectID, values.Get("id"), values.Get("name"))
		default:
			_, err = s.projectMetadata.CreateVersion(r.Context(), actorID, authority, projectID, values.Get("name"), values.Get("released") == "true")
		}
	case "fields":
		switch action {
		case "link":
			seq, _ := strconv.Atoi(values.Get("sequence"))
			err = s.projectMetadata.LinkCustomField(r.Context(), actorID, authority, projectID, values.Get("field_id"), seq)
		case "unlink":
			err = s.projectMetadata.UnlinkCustomField(r.Context(), actorID, authority, projectID, values.Get("field_id"))
		case "update_type":
			err = s.projectMetadata.UpdateCustomFieldType(r.Context(), actorID, authority, values.Get("field_id"), values.Get("field_type"))
		case "delete":
			err = s.projectMetadata.DeleteCustomField(r.Context(), actorID, authority, values.Get("field_id"))
		case "retire":
			err = s.projectMetadata.RetireCustomField(r.Context(), actorID, authority, values.Get("field_id"))
		default:
			_, err = s.projectMetadata.CreateCustomField(r.Context(), actorID, authority, values.Get("name"), values.Get("field_type"))
		}
	}
	switch {
	case err == nil:
		http.Redirect(w, r, adminProjectsPath+"/"+projectID+"/"+kind, http.StatusSeeOther)
	case errors.Is(err, projects.ErrAdminProjectNotFound):
		s.adminProjectNotFound(w, r)
	case errors.Is(err, projects.ErrDuplicateMetadata), errors.Is(err, projects.ErrMetadataInvalid):
		http.Error(w, strings.ToUpper(err.Error()[:1])+err.Error()[1:], http.StatusUnprocessableEntity)
	case errors.Is(err, projects.ErrMetadataConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, "Project metadata is unavailable.", http.StatusServiceUnavailable)
	}
}

var metadataListTmpl = template.Must(template.New("metadata-list").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>{{.Title}}</title></head>
<body><h1>{{.Title}}</h1>
<form method="post" action="/workspace/admin/projects/{{.ProjectID}}/{{.Kind}}">
  <input type="hidden" name="form_proof" value="{{.FormProof}}">
  <input type="text" name="name" maxlength="64" required>
  <button type="submit">Add</button>
</form>
<ul>
{{range .Categories}}<li data-id="{{.ID}}">{{.Name}} ({{if .Enabled}}active{{else}}retired{{end}})</li>{{end}}
{{range .Versions}}<li data-id="{{.ID}}">{{.Name}} ({{if .Retired}}retired{{else}}active{{end}})</li>{{end}}
{{range .Fields}}<li data-id="{{.ID}}">{{.Name}} [{{.FieldType}}]</li>{{end}}
</ul>
</body></html>`))
