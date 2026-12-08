package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const namedViewsPath = "/workspace/views"

// NamedViewStore persists and lists owner-scoped private named views.
// SR-342-0
type NamedViewStore interface {
	SaveNamed(ctx context.Context, actor, scope, name string, filter reporting.CompatibilityFilter) (reporting.NamedView, error)
	ListNamed(ctx context.Context, actor, scope string) ([]reporting.NamedView, error)
}

type namedViewEndpoints struct {
	store  NamedViewStore
	secret [32]byte
}

// AttachNamedViews wires the private named-view store and initializes its form-token secret.
// SR-342-0
func (s *Server) AttachNamedViews(store NamedViewStore) error {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	s.namedViews = &namedViewEndpoints{store: store, secret: secret}
	return nil
}

func (n *namedViewEndpoints) sign(binding identity.SessionBinding, actorID, scope string) string {
	mac := hmac.New(sha256.New, n.secret[:])
	digest := binding.Digest()
	mac.Write(digest[:])
	mac.Write([]byte{0})
	mac.Write([]byte(actorID))
	mac.Write([]byte{0})
	mac.Write([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (n *namedViewEndpoints) verify(binding identity.SessionBinding, actorID, scope, token string) bool {
	if token == "" {
		return false
	}
	expected := n.sign(binding, actorID, scope)
	return hmac.Equal([]byte(expected), []byte(token))
}

func (s *Server) handleNamedViewsRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != namedViewsPath {
		return false
	}
	switch r.Method {
	case http.MethodGet:
		s.namedViewsGet(w, r)
	case http.MethodPost:
		s.namedViewsPost(w, r)
	default:
		methodNotAllowed(w, "GET, POST")
	}
	return true
}

func (s *Server) resolveNamedViewScope(ctx context.Context, actorID, rawProject string) (string, bool, error) {
	scope := strings.TrimSpace(rawProject)
	if scope == "" {
		return "", true, nil
	}
	if s.projects == nil {
		return "", false, projects.ErrUnavailable
	}
	if _, err := s.projects.Lookup(ctx, actorID, scope); err != nil {
		return "", false, err
	}
	return scope, true, nil
}

func (s *Server) activeFilterForSave(ctx context.Context, token, actorID, scope, viewMode, filterKey string) reporting.CompatibilityFilter {
	var cfg reporting.FilterConfig
	if s.compatibilityFilters != nil {
		cfg = s.compatibilityFilters.config
		if viewMode == "temporary" && filterKey != "" && s.compatibilityFilters.state != nil {
			if snap, err := s.compatibilityFilters.state.Resolve(token, actorID, scope, filterKey); err == nil {
				return snap.Filter
			}
		}
		if s.compatibilityFilters.store != nil {
			if working, err := s.compatibilityFilters.store.Working(ctx, actorID, scope, cfg.Defaults(false)); err == nil {
				return working
			}
		}
	}
	return cfg.Defaults(false)
}

func (s *Server) namedViewsGet(w http.ResponseWriter, r *http.Request) {
	token, actorID, ok := s.requireAdminSession(w, r)
	if !ok {
		return
	}
	scope, _, err := s.resolveNamedViewScope(r.Context(), actorID, r.URL.Query().Get("project"))
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			http.Error(w, "Saved views are unavailable.", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Project not found.", http.StatusNotFound)
		return
	}
	s.renderNamedViews(w, r, token, actorID, scope, "", "", http.StatusOK)
}

func (s *Server) namedViewsPost(w http.ResponseWriter, r *http.Request) {
	token, actorID, ok := s.requireAdminSession(w, r)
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
	switch strings.ToLower(strings.TrimSpace(values.Get("is_public"))) {
	case "true", "1", "on", "yes":
		http.Error(w, "Public sharing is not permitted.", http.StatusForbidden)
		return
	}
	scope, _, err := s.resolveNamedViewScope(r.Context(), actorID, values.Get("project"))
	if err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			http.Error(w, "Saved views are unavailable.", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Project not found.", http.StatusNotFound)
		return
	}
	if s.namedViews == nil || s.namedViews.store == nil {
		http.Error(w, "Saved views are unavailable.", http.StatusServiceUnavailable)
		return
	}
	var validToken bool
	if !s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		validToken = s.namedViews.verify(binding, actorID, scope, values.Get("form_token"))
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	if !validToken {
		http.Error(w, "Invalid form token.", http.StatusForbidden)
		return
	}

	rawName := values.Get("name")
	active := s.activeFilterForSave(r.Context(), token, actorID, scope, values.Get("view"), values.Get("filter"))
	saved, err := s.namedViews.store.SaveNamed(r.Context(), actorID, scope, rawName, active)
	if err != nil {
		switch {
		case errors.Is(err, reporting.ErrNamedViewForbidden):
			http.Error(w, "Named view creation is forbidden.", http.StatusForbidden)
		case errors.Is(err, reporting.ErrNamedViewInvalid):
			s.renderNamedViews(w, r, token, actorID, scope, rawName, "View name must be 1 to 64 characters.", http.StatusUnprocessableEntity)
		case errors.Is(err, reporting.ErrNamedViewExists):
			s.renderNamedViews(w, r, token, actorID, scope, rawName, "A saved view with that name already exists in this scope.", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "Saved views are unavailable.", http.StatusServiceUnavailable)
		}
		return
	}
	dest := fmt.Sprintf("%s?project=%s&saved=%s", namedViewsPath, url.QueryEscape(scope), url.QueryEscape(saved.ID))
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) renderNamedViews(w http.ResponseWriter, r *http.Request, token, actorID, scope, draftName, errMsg string, status int) {
	var views []reporting.NamedView
	canManage := true
	if s.namedViews != nil && s.namedViews.store != nil {
		var err error
		views, err = s.namedViews.store.ListNamed(r.Context(), actorID, scope)
		if errors.Is(err, reporting.ErrNamedViewForbidden) {
			canManage = false
			views = nil
		} else if err != nil {
			http.Error(w, "Saved views are unavailable.", http.StatusServiceUnavailable)
			return
		}
	}
	var formToken, compatToken string
	s.sessions.WithSession(token, func(binding identity.SessionBinding, _, _ time.Time) {
		if s.namedViews != nil {
			formToken = s.namedViews.sign(binding, actorID, scope)
		}
	})
	if s.compatibilityFilters != nil {
		compatToken = s.compatibilityFilters.sign(reporting.Request{Session: token, Actor: actorID, Project: scope}, "restore")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = namedViewsTmpl.Execute(w, struct {
		Scope       string
		Views       []reporting.NamedView
		CanManage   bool
		FormToken   string
		CompatToken string
		DraftName   string
		Error       string
		SavedID     string
		ViewMode    string
		FilterKey   string
	}{
		Scope:       scope,
		Views:       views,
		CanManage:   canManage,
		FormToken:   formToken,
		CompatToken: compatToken,
		DraftName:   draftName,
		Error:       errMsg,
		SavedID:     r.URL.Query().Get("saved"),
		ViewMode:    r.URL.Query().Get("view"),
		FilterKey:   r.URL.Query().Get("filter"),
	})
}

var namedViewsTmpl = template.Must(template.New("named-views").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Saved Views</title></head>
<body>
<nav><a href="/workspace{{if .Scope}}?project={{.Scope}}{{end}}">Workspace</a></nav>
<h1>Private Saved Views</h1>
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
{{if .SavedID}}<p data-saved-id="{{.SavedID}}">Saved private view.</p>{{end}}
{{if .CanManage}}
<form method="post" action="/workspace/views">
  <input type="hidden" name="form_token" value="{{.FormToken}}">
  <input type="hidden" name="project" value="{{.Scope}}">
  <input type="hidden" name="view" value="{{.ViewMode}}">
  <input type="hidden" name="filter" value="{{.FilterKey}}">
  <label for="view-name">View name</label>
  <input id="view-name" name="name" type="text" maxlength="64" value="{{.DraftName}}" required>
  <button type="submit">Save Private View</button>
</form>
{{end}}
<ul>
{{range .Views}}
  <li data-view-id="{{.ID}}">
    <span>{{.Name}}</span>
    {{if $.CompatToken}}
    <form method="post" action="/workspace/filter-actions" style="display:inline">
      <input type="hidden" name="form_token" value="{{$.CompatToken}}">
      <input type="hidden" name="project" value="{{$.Scope}}">
      <input type="hidden" name="action" value="restore">
      <input type="hidden" name="named_filter" value="{{.ID}}">
      <button type="submit">Apply to workspace</button>
    </form>
    {{end}}
  </li>
{{else}}
  <li>No private saved views.</li>
{{end}}
</ul>
</body></html>`))
