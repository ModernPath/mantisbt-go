package web

import (
	"errors"
	"html/template"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	projectsPath             = "/workspace/projects"
	selectProject            = "select"
	selectProjectFilterScope = "select-filter-scope"
)

// Hide a page before history caches it, and reload a restored copy before revealing it.
const protectedHistory = `<script>
window.addEventListener("pagehide", () => { document.body.hidden = true })
window.addEventListener("pageshow", (event) => {
  if (event.persisted) window.location.reload()
})
</script>`

var projectsTemplate = template.Must(template.New("project-chooser").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Choose project · MantisBT</title></head>
<body><main><h1>Choose project</h1>{{if .Return}}<p><a href="{{.Return}}">Back to current view</a></p>{{end}}
{{if .Choices}}<ul>{{range .Choices}}<li><a href="{{.Href}}">{{.Name}}</a></li>{{end}}</ul>{{else}}<p>No accessible projects</p>{{end}}</main>` + protectedHistory + `</body></html>`))

func (s *Server) AttachProjects(reader projects.Reader) { s.projects = reader }

// routeID matches literal paths before any router normalization of dot or empty segments.
func routeID(path, prefix, action string, emptySegment bool) (string, bool) {
	tail, matched := strings.CutPrefix(path, prefix+"/")
	if !matched {
		return "", false
	}
	if tail == action {
		return "", true
	}
	value, matched := strings.CutSuffix(tail, "/"+action)
	if !matched || strings.Contains(value, "/") || (!emptySegment && value == "") {
		return "", false
	}
	return value, true
}

// UR-267-0: authorize actor and selection before displaying or redirecting.
func (s *Server) projectChooser(w http.ResponseWriter, r *http.Request, action, projectID string) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		http.Error(w, "Session required.", http.StatusUnauthorized)
		return
	}
	var selection reporting.Request
	if action != selectProject {
		selection, ok = s.chooserContext(w, r, actor)
		if !ok {
			return
		}
	}
	if action != "" {
		if !id.IsCanonical(projectID) || s.projects == nil {
			projectUnavailable(w)
			return
		}
		if _, err := s.projects.Lookup(r.Context(), actor, projectID); err != nil {
			projectLookupFailure(w, err)
			return
		}
		target := reporting.Request{Project: projectID}
		if selection.Project == projectID {
			target.View, target.Filter = selection.View, selection.Filter
		} else if selection.View == "working" {
			target.View = "working"
		}
		http.Redirect(w, r, queueURL(target, 0, ""), http.StatusSeeOther)
		return
	}
	var allowed []projects.Project
	if s.projects != nil {
		var err error
		allowed, err = s.projects.List(r.Context(), actor)
		if err != nil {
			projectLookupFailure(w, err)
			return
		}
	}
	type choice struct{ Href, Name string }
	view := struct {
		Return  string
		Choices []choice
	}{}
	selectionAction := selectProject
	if selection.View != "" {
		view.Return = queueURL(selection, 0, "")
		selectionAction = selectProjectFilterScope
	}
	for _, project := range allowed {
		path := projectsPath + "/" + project.ID + "/" + selectionAction
		view.Choices = append(view.Choices, choice{Href: filterURL(path, selection), Name: project.Name})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = projectsTemplate.Execute(w, view)
}

// Keep the authorized compatibility selection on picker navigation. The same
// project can reopen its key. A different project gets its own view scope.
func (s *Server) chooserContext(w http.ResponseWriter, r *http.Request, actor string) (reporting.Request, bool) {
	var req reporting.Request
	if s.compatibilityFilters == nil || r.URL.RawQuery == "" {
		return req, true
	}
	fields, valid := workspaceQuery(r.URL.RawQuery)
	if !valid {
		http.Error(w, "Invalid workspace query.", http.StatusBadRequest)
		return req, false
	}
	if len(fields["view"]) == 0 && len(fields["filter"]) == 0 {
		return req, true
	}
	req.Actor, req.Session, req.RawQueryBytes = actor, requestSession(r), len(r.URL.RawQuery)
	if !s.compatibilityFilters.scope(w, r, fields, &req) {
		return req, false
	}
	if err := s.compatibilityFilters.Parse(r.Context(), fields, &req); err != nil {
		queueFailure(w, err)
		return req, false
	}
	return req, true
}

func projectLookupFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, projects.ErrUnavailable) {
		projectUnavailable(w)
		return
	}
	http.Error(w, "Unable to load projects.", http.StatusInternalServerError)
}

func projectUnavailable(w http.ResponseWriter) {
	http.Error(w, "Project unavailable.", http.StatusNotFound)
}
