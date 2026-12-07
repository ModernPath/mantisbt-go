package web

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

const adminAccountsPath = "/workspace/admin/accounts"

// AttachSiteRoleReader wires durable site_roles lookup for account administration.
// SR-371-0
func (s *Server) AttachSiteRoleReader(r identity.SiteRoleReader) {
	s.siteRoleReader = r
}

func (s *Server) handleAccountAdminRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != adminAccountsPath && !strings.HasPrefix(path, adminAccountsPath+"/") {
		return false
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return true
	}
	actorID, authority, ok := s.requireRecentAdminProof(w, r)
	if !ok {
		return true
	}
	_ = actorID
	if authority != projects.SiteAuthorityAdministrator {
		http.Error(w, "Account not found.", http.StatusNotFound)
		return true
	}
	if path == adminAccountsPath {
		limit, offset := 50, 0
		if raw := r.URL.Query().Get("limit"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v <= 0 || v > 100 {
				http.Error(w, "Invalid pagination.", http.StatusBadRequest)
				return true
			}
			limit = v
		}
		if raw := r.URL.Query().Get("offset"); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				http.Error(w, "Invalid pagination.", http.StatusBadRequest)
				return true
			}
			offset = v
		}
		page, err := s.sessions.ListAccounts(r.Context(), r.URL.Query().Get("q"), limit, offset, s.siteRoleReader)
		if err != nil {
			http.Error(w, "Accounts unavailable.", http.StatusServiceUnavailable)
			return true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = accountIndexTmpl.Execute(w, page)
		return true
	}
	accountID := strings.TrimPrefix(path, adminAccountsPath+"/")
	if accountID == "" || strings.Contains(accountID, "/") {
		http.Error(w, "Account not found.", http.StatusNotFound)
		return true
	}
	acc, found, err := s.sessions.LookupAccount(r.Context(), accountID, s.siteRoleReader)
	if err != nil {
		http.Error(w, "Accounts unavailable.", http.StatusServiceUnavailable)
		return true
	}
	if !found {
		http.Error(w, "Account not found.", http.StatusNotFound)
		return true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = accountDetailTmpl.Execute(w, acc)
	return true
}

var accountIndexTmpl = template.Must(template.New("account-index").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Manage Accounts</title></head>
<body><h1>Manage Accounts</h1><p>Total: {{.Total}}</p>
<ul>{{range .Entries}}<li data-account-id="{{.ID}}"><a href="/workspace/admin/accounts/{{.ID}}">{{.Username}}</a> ({{.DisplayName}}) [{{if .Enabled}}enabled{{else}}disabled{{end}}] {{.SiteRole}}</li>{{end}}</ul>
</body></html>`))

var accountDetailTmpl = template.Must(template.New("account-detail").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Account Detail</title></head>
<body><h1>Account Detail</h1>
<dl data-account-id="{{.ID}}"><dt>Username</dt><dd>{{.Username}}</dd><dt>Display Name</dt><dd>{{.DisplayName}}</dd><dt>Enabled</dt><dd>{{.Enabled}}</dd><dt>Site Role</dt><dd>{{.SiteRole}}</dd></dl>
</body></html>`))
