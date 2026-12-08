package api

import (
	"net/http"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

type accountToken struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at"`
	Scope     scopeBody  `json:"scope"`
}

type accountResponse struct {
	ID          string       `json:"id"`
	Username    string       `json:"username"`
	DisplayName string       `json:"display_name"`
	Token       accountToken `json:"token"`
}

// account exposes only the presenting token and the verified owner's permitted
// profile. Account reads have no project operation and therefore no scope gate.
// SR-395 c:1ed3ffb4; a disabled owner is refused at authentication (c:dd5b5c20).
func (s *Server) account(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
	if s.options.Profiles == nil {
		WriteError(w, r, http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil)
		return
	}
	token := principal.Token
	profile, enabled := s.options.Profiles.Profile(token.OwnerID)
	if !enabled {
		WriteError(w, r, http.StatusForbidden, "account_disabled", "Access denied.", nil)
		return
	}
	operations := make([]string, len(token.Scope.Operations))
	for i, operation := range token.Scope.Operations {
		operations[i] = string(operation)
	}
	writeJSON(w, http.StatusOK, accountResponse{
		ID: token.OwnerID, Username: profile.Username, DisplayName: profile.DisplayName,
		Token: accountToken{
			ID: token.ID, Name: token.Name, ExpiresAt: token.ExpiresAt,
			Scope: scopeBody{Projects: token.Scope.Projects, Operations: operations},
		},
	})
}
