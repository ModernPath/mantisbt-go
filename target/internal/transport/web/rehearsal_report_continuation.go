package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sync"
	"time"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
)

const (
	reportEntryPath      = "/workspace/report-issue"
	reportSignInPath     = reportEntryPath + "/sign-in"
	reportIntentCookie   = "__Host-mantis_report_intent"
	reportIntentDuration = 5 * time.Minute
	reportIntentLimit    = 1024
)

type ReportPreferenceStore interface {
	Choices(context.Context, string) ([]projects.ReportChoice, string, error)
	Select(context.Context, string, string, bool) error
}

type reportContinuation struct {
	store   ReportPreferenceStore
	now     func() time.Time
	mutex   sync.Mutex
	pending map[string]reportIntent
}

type reportIntent struct {
	project string
	expires time.Time
}

func (s *Server) AttachReportContinuation(store ReportPreferenceStore) {
	s.reportContinuation = &reportContinuation{store: store, now: time.Now, pending: make(map[string]reportIntent)}
}

var reportChooserTemplate = template.Must(template.New("report-choice").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Choose a project · MantisBT</title></head>
<body><main><h1>Choose a project to report an issue</h1>{{range .}}
<form method="post" action="/workspace/report-issue" data-report-continuation-project="{{.ID}}">
<h2>{{.Name}}</h2><input type="hidden" name="project" value="{{.ID}}"><input type="hidden" name="form_token" value="{{.Token}}">
{{if .MayDefault}}<label><input type="checkbox" name="make_default" value="1"> Make default</label>{{end}}
<button type="submit">Continue</button></form>{{end}}</main>` + protectedHistory + `</body></html>`))

type reportChoiceView struct {
	ID, Name, Token string
	MayDefault      bool
}

func (s *Server) reportEntry(w http.ResponseWriter, r *http.Request) {
	if s.reportContinuation == nil || s.reports == nil {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.openReportEntry(w, r)
	case http.MethodPost:
		s.selectReportProject(w, r)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

func (s *Server) openReportEntry(w http.ResponseWriter, r *http.Request) {
	var project string
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		fields, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(fields) != 1 || !validField(fields["project"]) || !id.IsCanonical(fields.Get("project")) {
			badReport(w)
			return
		}
		project = fields.Get("project")
	}
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		token, err := s.reportContinuation.issue(project)
		if err != nil {
			reportFailure(w, err)
			return
		}
		http.SetCookie(w, reportIntentHeader(token, false))
		http.Redirect(w, r, reportSignInPath, http.StatusSeeOther)
		return
	}
	choices, preferred, err := s.reportContinuation.store.Choices(r.Context(), actor)
	if err != nil {
		reportFailure(w, err)
		return
	}
	if project != "" {
		for _, choice := range choices {
			if choice.ID == project {
				http.Redirect(w, r, canonicalReportURL(project), http.StatusSeeOther)
				return
			}
		}
		reportFailure(w, issues.ErrProjectUnavailable)
		return
	}
	for _, choice := range choices {
		if choice.ID == preferred {
			http.Redirect(w, r, canonicalReportURL(preferred), http.StatusSeeOther)
			return
		}
	}
	if len(choices) == 1 && choices[0].Leaf {
		http.Redirect(w, r, canonicalReportURL(choices[0].ID), http.StatusSeeOther)
		return
	}
	view := make([]reportChoiceView, 0, len(choices))
	for _, choice := range choices {
		if choice.Leaf {
			view = append(view, reportChoiceView{ID: choice.ID, Name: choice.Name,
				Token:      s.reports.sign("report-continuation", actor, session, choice.ID, ""),
				MayDefault: len(choices) > 1 && choice.TopLevelID != ""})
		}
	}
	if len(view) == 0 {
		reportFailure(w, issues.ErrProjectUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = reportChooserTemplate.Execute(w, view)
}

func (s *Server) selectReportProject(w http.ResponseWriter, r *http.Request) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		reportRefusal(w, http.StatusUnauthorized, "session_required", "Sign in to report an issue.")
		return
	}
	body, ok := s.readForm(w, r)
	if !ok {
		return
	}
	fields, err := url.ParseQuery(body)
	mark, marked := fields["make_default"]
	if r.URL.RawQuery != "" || r.URL.ForceQuery || err != nil || !validField(fields["project"]) ||
		!id.IsCanonical(fields.Get("project")) || !validField(fields["form_token"]) ||
		(len(fields) != 2 && !(len(fields) == 3 && marked)) || (marked && (!validField(mark) || mark[0] != "1")) {
		badReport(w)
		return
	}
	project := fields.Get("project")
	if !equalSignature(fields.Get("form_token"), s.reports.sign("report-continuation", actor, session, project, "")) {
		reportRefusal(w, http.StatusForbidden, "invalid_form_token", "Reopen the project chooser and try again.")
		return
	}
	if current, live := s.sessions.Actor(session); !live || current != actor {
		reportRefusal(w, http.StatusUnauthorized, "session_required", "Sign in to report an issue.")
		return
	}
	if err := s.reportContinuation.store.Select(r.Context(), actor, project, marked); err != nil {
		if errors.Is(err, projects.ErrUnavailable) {
			err = issues.ErrProjectUnavailable
		}
		reportFailure(w, err)
		return
	}
	http.Redirect(w, r, canonicalReportURL(project), http.StatusSeeOther)
}

func canonicalReportURL(project string) string { return "/workspace/issues/new?project=" + project }

func reportEntryURL(project string) string {
	if project == "" {
		return reportEntryPath
	}
	return reportEntryPath + "?project=" + project
}

func (c *reportContinuation) issue(project string) (string, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(entropy[:])
	c.mutex.Lock()
	defer c.mutex.Unlock()
	now := c.now()
	var oldest string
	for key, intent := range c.pending {
		if !now.Before(intent.expires) {
			delete(c.pending, key)
		} else if oldest == "" || intent.expires.Before(c.pending[oldest].expires) {
			oldest = key
		}
	}
	if len(c.pending) >= reportIntentLimit {
		delete(c.pending, oldest)
	}
	c.pending[token] = reportIntent{project: project, expires: now.Add(reportIntentDuration)}
	return token, nil
}

// consume deletes the proof-matched browser intent, including an expired one.
// A successful continuation sign-in can resume it only once.
func (c *reportContinuation) consume(r *http.Request, w http.ResponseWriter) (string, bool) {
	cookie, err := r.Cookie(reportIntentCookie)
	if err != nil {
		return "", false
	}
	http.SetCookie(w, reportIntentHeader("", true))
	c.mutex.Lock()
	defer c.mutex.Unlock()
	intent, present := c.pending[cookie.Value]
	delete(c.pending, cookie.Value)
	if present && c.now().Before(intent.expires) {
		return reportEntryURL(intent.project), true
	}
	return "", false
}

func (s *Server) reportIntentProof(r *http.Request) string {
	cookie, err := r.Cookie(reportIntentCookie)
	if err != nil || s.reports == nil || !signatureValue(cookie.Value) {
		return ""
	}
	return s.reports.sign("report-intent", "", "", "", cookie.Value)
}

func reportIntentHeader(token string, remove bool) *http.Cookie {
	cookie := &http.Cookie{Name: reportIntentCookie, Value: token, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(reportIntentDuration.Seconds())}
	if remove {
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(1, 0).UTC()
	}
	return cookie
}
