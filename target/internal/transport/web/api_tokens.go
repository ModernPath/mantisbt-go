package web

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

const (
	apiTokensPath      = "/workspace/account/api-tokens"
	apiTokenRevokePath = apiTokensPath + "/revoke"
	// The settings expiry is a UTC date and time as an HTML datetime-local
	// input submits it, with or without seconds (SR-351-0 c:f0baf098).
	expiryMinuteLayout = "2006-01-02T15:04"
	expirySecondLayout = "2006-01-02T15:04:05"
	tokenDateLayout    = "2006-01-02 15:04"
)

// TokenSettings is Identity's token management used by the settings page.
type TokenSettings interface {
	Protected(owner string) bool
	Projects(ctx context.Context, owner string) ([]identity.ProjectRef, error)
	List(ctx context.Context, owner string) ([]identity.Token, error)
	Create(ctx context.Context, request identity.CreateRequest) (identity.Issued, error)
	Revoke(ctx context.Context, owner, id string) (identity.Token, error)
}

// AttachAPITokens enables the API token settings page.
func (s *Server) AttachAPITokens(tokens TokenSettings) { s.tokens = tokens }

var apiTokensTemplate = template.Must(template.New("api-tokens").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>API tokens · MantisBT</title></head>
<body><main><h1>API tokens</h1>
{{- if .Issued}}
<section id="api-token-issued"><p>Token to use for accessing API.</p>
<div class="well" id="api-token-value">{{.Issued}}</div>
<p role="note">Please make sure to save it, this token will only be displayed once.</p>
<p><a href="/workspace/account/api-tokens">Back to API tokens</a></p></section>
{{- else if .Revoked}}
<p role="status">API token "{{.Revoked}}" revoked.</p>
<p><a href="/workspace/account/api-tokens">Back to API tokens</a></p>
{{- else}}
<form method="post" action="/workspace/account/api-tokens" id="create-api-token">
<label for="token_name">Token name</label><input id="token_name" name="token_name" maxlength="128">
<fieldset><legend>Projects (none chosen: every project you can see)</legend>
{{- range .Projects}}<label><input type="checkbox" name="project" value="{{.ID}}"> {{.Name}}</label>{{end}}</fieldset>
<fieldset><legend>Operations (none chosen: all)</legend>
{{- range .Operations}}<label><input type="checkbox" name="operation" value="{{.}}"> {{.}}</label>{{end}}</fieldset>
<label for="expires_at">Expires (UTC, optional)</label><input id="expires_at" name="expires_at" type="datetime-local">
<button type="submit">Create API token</button>
</form>
<div id="api-token-list-div"><table><thead><tr><th>Token name</th><th>Created</th><th>Last used</th><th>Actions</th></tr></thead><tbody>
{{- range .Tokens}}
<tr><td>{{.Name}}</td><td>{{.Created}}</td><td>{{.LastUsed}}</td><td><form method="post" action="/workspace/account/api-tokens/revoke"><input type="hidden" name="token_id" value="{{.ID}}"><button type="submit">Revoke</button></form></td></tr>
{{- end}}
</tbody></table></div>
{{- end}}
<p><a href="/workspace">Back to workspace</a></p>
</main></body></html>`))

type tokenRow struct{ ID, Name, Created, LastUsed string }

type apiTokensView struct {
	Issued     string
	Revoked    string
	Projects   []identity.ProjectRef
	Operations []identity.Operation
	Tokens     []tokenRow
}

// apiTokens serves the settings page, its create form and revocation
// (UR-288-0, UR-289-0, UR-290-0).
func (s *Server) apiTokens(w http.ResponseWriter, r *http.Request, revoke bool) {
	if s.tokens == nil {
		http.NotFound(w, r)
		return
	}
	var form url.Values
	switch {
	case revoke && r.Method != http.MethodPost:
		methodNotAllowed(w, "POST")
		return
	case r.Method == http.MethodPost:
		// SR-351-0 c:5c8bd07c EC-6: same-origin before any mutation.
		body, ok := s.readForm(w, r)
		if !ok {
			return
		}
		var err error
		if form, err = url.ParseQuery(body); err != nil || r.URL.RawQuery != "" {
			http.Error(w, "Invalid API token request.", http.StatusBadRequest)
			return
		}
	case r.Method != http.MethodGet:
		methodNotAllowed(w, "GET, POST")
		return
	}
	actorID, authenticated := s.sessions.Actor(requestSession(r))
	if _, enabled := s.sessions.Profile(actorID); !authenticated || !enabled {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return
	}
	// SR-349-0 c:d643fb8b a protected account gets 403 for the whole page.
	if s.tokens.Protected(actorID) {
		http.Error(w, "Your account is protected: API tokens cannot be viewed or changed.", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && !s.allowMutation(w, actorID) {
		return
	}
	switch {
	case revoke:
		s.revokeAPIToken(w, r, actorID, form)
	case r.Method == http.MethodPost:
		s.createAPIToken(w, r, actorID, form)
	default:
		s.renderAPITokens(w, r, actorID, apiTokensView{})
	}
}

func (s *Server) createAPIToken(w http.ResponseWriter, r *http.Request, actorID string, form url.Values) {
	request := identity.CreateRequest{Owner: actorID}
	for name, values := range form {
		switch name {
		case "token_name", "expires_at":
			if !validField(values) {
				http.Error(w, "Invalid API token request.", http.StatusBadRequest)
				return
			}
		case "project", "operation":
		default:
			http.Error(w, "Invalid API token request.", http.StatusBadRequest)
			return
		}
	}
	request.Name = form.Get("token_name")
	request.Projects = form["project"]
	request.Operations = form["operation"]
	if raw := form.Get("expires_at"); raw != "" {
		at, err := time.ParseInLocation(expiryMinuteLayout, raw, time.UTC)
		if err != nil {
			at, err = time.ParseInLocation(expirySecondLayout, raw, time.UTC)
		}
		if err != nil {
			http.Error(w, "Invalid expiry: use YYYY-MM-DDTHH:MM in UTC.", http.StatusBadRequest) // SR-351-0 c:f0baf098
			return
		}
		request.Expiry = identity.ExpiryChoice{Set: true, At: &at}
	}
	issued, err := s.tokens.Create(r.Context(), request)
	if err != nil {
		tokenFailure(w, err)
		return
	}
	// UR-288-0 c:7b75171c the value is shown once, in this response only.
	s.renderAPITokens(w, r, actorID, apiTokensView{Issued: issued.Value})
}

func (s *Server) revokeAPIToken(w http.ResponseWriter, r *http.Request, actorID string, form url.Values) {
	if len(form) != 1 || !validField(form["token_id"]) {
		http.Error(w, "Invalid API token request.", http.StatusBadRequest)
		return
	}
	token, err := s.tokens.Revoke(r.Context(), actorID, form.Get("token_id"))
	if err != nil {
		tokenFailure(w, err) // SR-350-0 c:85773701 c:a02d36c7
		return
	}
	// UR-290-0 c:2fc6e228 a message naming the token with a link back to the page.
	s.renderAPITokens(w, r, actorID, apiTokensView{Revoked: token.Name})
}

func (s *Server) renderAPITokens(w http.ResponseWriter, r *http.Request, actorID string, view apiTokensView) {
	if view.Issued == "" && view.Revoked == "" {
		visible, err := s.tokens.Projects(r.Context(), actorID)
		if err != nil {
			http.Error(w, "API tokens unavailable.", http.StatusServiceUnavailable)
			return
		}
		// SR-349-0 c:416c1ae4 only the owner's tokens, in the legacy order.
		tokens, err := s.tokens.List(r.Context(), actorID)
		if err != nil {
			http.Error(w, "API tokens unavailable.", http.StatusServiceUnavailable)
			return
		}
		view.Projects, view.Operations = visible, identity.TokenOperations
		for _, token := range tokens {
			// SR-349-0 c:baf6430b no value or digest is rendered; UR-289-0 c:3fc52b9b name, creation and last use.
			row := tokenRow{ID: token.ID, Name: token.Name, Created: token.CreatedAt.UTC().Format(tokenDateLayout), LastUsed: "Never used"}
			if token.LastUsedAt != nil {
				row.LastUsed = token.LastUsedAt.UTC().Format(tokenDateLayout)
			}
			view.Tokens = append(view.Tokens, row)
		}
	}
	var body bytes.Buffer
	if err := apiTokensTemplate.Execute(&body, view); err != nil {
		http.Error(w, "API tokens unavailable.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(body.Bytes())
}

func tokenFailure(w http.ResponseWriter, err error) {
	var invalid identity.InvalidTokenRequest
	switch {
	case errors.As(err, &invalid):
		http.Error(w, invalid.Reason, http.StatusBadRequest)
	case errors.Is(err, identity.ErrAccountProtected):
		http.Error(w, "Your account is protected: API tokens cannot be viewed or changed.", http.StatusForbidden)
	case errors.Is(err, identity.ErrTokenNotFound):
		http.Error(w, "API token not found.", http.StatusNotFound)
	default:
		http.Error(w, "API tokens unavailable.", http.StatusServiceUnavailable)
	}
}
