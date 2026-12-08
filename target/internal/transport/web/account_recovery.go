package web

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

const (
	accountRecoveryPath = "/workspace/account/recovery"
	accountPasswordPath = "/workspace/account/password"
)

// AttachRecovery wires account recovery and self-service password/email updates.
// SR-376-0
func (s *Server) AttachRecovery(svc *identity.RecoveryService) {
	s.recovery = svc
}

func (s *Server) handleAccountRecoveryRoute(w http.ResponseWriter, r *http.Request, path string) bool {
	switch path {
	case accountRecoveryPath:
		s.accountRecoveryEndpoint(w, r)
		return true
	case accountPasswordPath:
		s.accountPasswordEndpoint(w, r)
		return true
	default:
		return false
	}
}

func (s *Server) accountRecoveryEndpoint(w http.ResponseWriter, r *http.Request) {
	if s.recovery == nil {
		http.Error(w, "Account recovery unavailable.", http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodGet:
		token := r.URL.Query().Get("token")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = accountRecoveryTmpl.Execute(w, struct {
			Token   string
			Message string
			Error   string
		}{Token: token})
	case http.MethodPost:
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return
		}
		rawBody, ok := s.readForm(w, r)
		if !ok {
			return
		}
		values, err := url.ParseQuery(rawBody)
		if err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
		action := values.Get("action")
		if action == "" && values.Get("token") != "" {
			action = "confirm"
		}
		if action == "confirm" {
			err := s.recovery.ConsumeRecoveryToken(r.Context(), values.Get("token"), values.Get("new_password"))
			if err != nil {
				status := http.StatusForbidden
				msg := "Recovery token is invalid or expired."
				if errors.Is(err, identity.ErrWeakPassword) {
					status = http.StatusUnprocessableEntity
					msg = "Password must be 8 to 72 characters."
				} else if !errors.Is(err, identity.ErrTokenInvalid) {
					status = http.StatusServiceUnavailable
					msg = "Account recovery unavailable."
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(status)
				_ = accountRecoveryTmpl.Execute(w, struct {
					Token   string
					Message string
					Error   string
				}{Token: values.Get("token"), Error: msg})
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = accountRecoveryTmpl.Execute(w, struct {
				Token   string
				Message string
				Error   string
			}{Message: "Password updated. Sign in with your new password."})
			return
		}
		// action == "request" (default): always return uniform acknowledgement on valid/unknown email.
		if err := s.recovery.RequestRecovery(r.Context(), values.Get("email")); err != nil {
			http.Error(w, "Account recovery unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = accountRecoveryTmpl.Execute(w, struct {
			Token   string
			Message string
			Error   string
		}{Message: "If an account matches that email, a recovery link has been dispatched."})
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) accountPasswordEndpoint(w http.ResponseWriter, r *http.Request) {
	sessionToken := requestSession(r)
	actorID, signedIn := s.sessions.Actor(sessionToken)
	if !signedIn {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}
	if s.recovery == nil {
		http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
		return
	}
	var binding identity.SessionBinding
	if !s.sessions.WithSession(sessionToken, func(b identity.SessionBinding, _, _ time.Time) {
		binding = b
	}) {
		http.Error(w, "Authentication required.", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		formToken, err := s.adminConfirm.issue(binding)
		if err != nil {
			http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
			return
		}
		prof, _, err := s.recovery.Profile(r.Context(), actorID)
		if err != nil {
			http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = accountPasswordTmpl.Execute(w, struct {
			Email        string
			PendingEmail string
			FormToken    string
			Message      string
			Error        string
		}{
			Email:        prof.Email,
			PendingEmail: prof.PendingEmail,
			FormToken:    formToken,
		})
	case http.MethodPost:
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "Invalid origin.", http.StatusForbidden)
			return
		}
		rawBody, ok := s.readForm(w, r)
		if !ok {
			return
		}
		values, err := url.ParseQuery(rawBody)
		if err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
		if !s.adminConfirm.consume(values.Get("form_token"), binding) {
			http.Error(w, "Invalid form token.", http.StatusForbidden)
			return
		}
		nextToken, err := s.adminConfirm.issue(binding)
		if err != nil {
			http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
			return
		}
		prof, _, _ := s.recovery.Profile(r.Context(), actorID)
		render := func(status int, msg, errMsg string) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if status != http.StatusOK {
				w.WriteHeader(status)
			}
			_ = accountPasswordTmpl.Execute(w, struct {
				Email        string
				PendingEmail string
				FormToken    string
				Message      string
				Error        string
			}{
				Email:        prof.Email,
				PendingEmail: prof.PendingEmail,
				FormToken:    nextToken,
				Message:      msg,
				Error:        errMsg,
			})
		}

		if !s.sessions.ConfirmRecentProof(sessionToken, values.Get("current_password")) {
			render(http.StatusForbidden, "", "Current password verification failed.")
			return
		}
		switch values.Get("action") {
		case "email":
			if err := s.recovery.RequestEmailChange(r.Context(), actorID, values.Get("new_email")); err != nil {
				if errors.Is(err, identity.ErrInvalidEmail) {
					render(http.StatusUnprocessableEntity, "", "Enter a valid email address.")
					return
				}
				http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
				return
			}
			prof, _, _ = s.recovery.Profile(r.Context(), actorID)
			render(http.StatusOK, "Pending email change recorded.", "")
		default:
			if err := s.recovery.UpdatePassword(r.Context(), actorID, values.Get("new_password"), sessionToken); err != nil {
				if errors.Is(err, identity.ErrWeakPassword) {
					render(http.StatusUnprocessableEntity, "", "Password must be 8 to 72 characters.")
					return
				}
				http.Error(w, "Account credential service unavailable.", http.StatusServiceUnavailable)
				return
			}
			render(http.StatusOK, "Password updated.", "")
		}
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

var accountRecoveryTmpl = template.Must(template.New("account-recovery").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Account Recovery</title></head>
<body><main><h1>Account Recovery</h1>
{{if .Message}}<p role="status">{{.Message}}</p>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
{{if .Token}}
<form method="post" action="/workspace/account/recovery">
<input type="hidden" name="action" value="confirm">
<input type="hidden" name="token" value="{{.Token}}">
<label for="new_password">New Password</label><input id="new_password" name="new_password" type="password" required>
<button type="submit">Reset password</button>
</form>
{{else}}
<form method="post" action="/workspace/account/recovery">
<input type="hidden" name="action" value="request">
<label for="email">Email</label><input id="email" name="email" type="email" required>
<button type="submit">Request recovery</button>
</form>
{{end}}
</main></body></html>`))

var accountPasswordTmpl = template.Must(template.New("account-password").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Account Password &amp; Email</title></head>
<body><main><h1>Account Password &amp; Email</h1>
<p>Current email: <span id="current-email">{{.Email}}</span></p>
{{if .PendingEmail}}<p>Pending email: <span id="pending-email">{{.PendingEmail}}</span></p>{{end}}
{{if .Message}}<p role="status">{{.Message}}</p>{{end}}
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<form method="post" action="/workspace/account/password">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="action" value="password">
<label for="current_password">Current Password</label><input id="current_password" name="current_password" type="password" required>
<label for="new_password">New Password</label><input id="new_password" name="new_password" type="password" required>
<button type="submit">Update password</button>
</form>
<form method="post" action="/workspace/account/password">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="action" value="email">
<label for="current_password_email">Current Password</label><input id="current_password_email" name="current_password" type="password" required>
<label for="new_email">New Email</label><input id="new_email" name="new_email" type="email" required>
<button type="submit">Request email change</button>
</form>
</main></body></html>`))
