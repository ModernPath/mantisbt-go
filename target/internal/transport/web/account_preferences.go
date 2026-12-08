package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

const accountPreferencesPath = "/workspace/account/preferences"

// AttachPreferences wires actor-scoped self-service account preferences.
// SR-377-0
func (s *Server) AttachPreferences(svc *identity.PreferenceService) {
	s.preferences = svc
}

func (s *Server) handleAccountPreferencesRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != accountPreferencesPath {
		return false
	}
	sessionToken := requestSession(r)
	actorID, signedIn := s.sessions.Actor(sessionToken)
	if !signedIn {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return true
	}
	if s.preferences == nil {
		http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
		return true
	}
	var binding identity.SessionBinding
	if !s.sessions.WithSession(sessionToken, func(b identity.SessionBinding, _, _ time.Time) {
		binding = b
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return true
	}

	switch r.Method {
	case http.MethodGet:
		formToken, err := s.adminConfirm.issue(binding)
		if err != nil {
			http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
			return true
		}
		prefs, err := s.preferences.Load(r.Context(), actorID)
		if err != nil {
			http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
			return true
		}
		renderPreferences(w, http.StatusOK, prefs, formToken, "", "")
	case http.MethodPost:
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return true
		}
		rawBody, ok := s.readForm(w, r)
		if !ok {
			return true
		}
		values, err := url.ParseQuery(rawBody)
		if err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return true
		}
		if !s.adminConfirm.consume(values.Get("form_token"), binding) {
			http.Error(w, "Invalid form token.", http.StatusForbidden)
			return true
		}
		nextToken, err := s.adminConfirm.issue(binding)
		if err != nil {
			http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
			return true
		}
		if values.Get("action") == "reset" {
			prefs, err := s.preferences.Reset(r.Context(), actorID)
			if err != nil {
				http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
				return true
			}
			renderPreferences(w, http.StatusOK, prefs, nextToken, "Preferences reset to defaults.", "")
			return true
		}
		prefs, err := s.preferences.Save(r.Context(), actorID, values.Get("timezone"), values.Get("language"), values.Get("redirect_delay"))
		if err != nil {
			if errors.Is(err, identity.ErrInvalidPreference) {
				current, loadErr := s.preferences.Load(r.Context(), actorID)
				if loadErr != nil {
					http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
					return true
				}
				renderPreferences(w, http.StatusUnprocessableEntity, current, nextToken, "", "Enter allowlisted timezone, language, and redirect_delay (0..30).")
				return true
			}
			http.Error(w, "Account preferences unavailable.", http.StatusServiceUnavailable)
			return true
		}
		renderPreferences(w, http.StatusOK, prefs, nextToken, "Preferences saved.", "")
	default:
		methodNotAllowed(w, "GET, POST")
	}
	return true
}

func renderPreferences(w http.ResponseWriter, status int, prefs identity.AccountPreferences, formToken, message, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_ = accountPreferencesTmpl.Execute(w, struct {
		Prefs     identity.AccountPreferences
		Timezones []string
		Languages []string
		FormToken string
		Message   string
		Error     string
	}{
		Prefs:     prefs,
		Timezones: identity.AllowedTimezones,
		Languages: identity.AllowedLanguages,
		FormToken: formToken,
		Message:   message,
		Error:     errMsg,
	})
}

var accountPreferencesTmpl = template.Must(template.New("account-preferences").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Account Preferences</title></head>
<body><main><h1>Account Preferences</h1>
{{if .Message}}<p role="status">{{.Message}}</p>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<form method="post" action="/workspace/account/preferences">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="action" value="save">
<label for="timezone">Timezone<select id="timezone" name="timezone">{{range .Timezones}}<option value="{{.}}"{{if eq . $.Prefs.Timezone}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label for="language">Language<select id="language" name="language">{{range .Languages}}<option value="{{.}}"{{if eq . $.Prefs.Language}} selected{{end}}>{{.}}</option>{{end}}</select></label>
<label for="redirect_delay">Redirect Delay (seconds)<input id="redirect_delay" name="redirect_delay" type="number" min="0" max="30" value="{{.Prefs.RedirectDelay}}"></label>
<button type="submit">Save preferences</button>
</form>
<form method="post" action="/workspace/account/preferences">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="action" value="reset">
<button type="submit">Reset to defaults</button>
</form>
</main></body></html>`))
