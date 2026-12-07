package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"mantisbtmodern.local/pilot/internal/issues"
)

const maxReportBytes = 3 << 20

type reportHandler struct {
	service *issues.Reporting
	secret  [32]byte
}

type reportView struct {
	Project    issues.Project
	Report     issues.Report
	Token, Key string
	Errors     []issues.FieldError
}

func (v reportView) MultilineSummary() bool {
	return strings.ContainsAny(v.Report.Summary, "\r\n")
}

// The HTML parser strips one leading newline from textarea content.
var reportTemplate = template.Must(template.New("report").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Report issue · MantisBT</title></head>
<body><main><h1>Report issue</h1><p>Project: {{.Project.Name}}</p>
{{if .Errors}}<ul role="alert">{{range .Errors}}<li data-error-code="{{.Code}}">{{.Message}}</li>{{end}}</ul>{{end}}
<form method="post" action="/workspace/issues">
<input type="hidden" name="project" value="{{.Project.ID}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<input type="hidden" name="submission_key" value="{{.Key}}">
<label for="category">Category</label><select id="category" name="category" required>
<option value="">Choose a category</option>
{{range .Project.Categories}}<option value="{{.ID}}"{{if eq .ID $.Report.Category}} selected{{end}}>{{.Name}}</option>{{end}}
</select>
<label for="summary">Summary</label>{{if .MultilineSummary}}<textarea id="summary" name="summary" required>
{{.Report.Summary}}</textarea>{{else}}<input id="summary" name="summary" value="{{.Report.Summary}}" required>{{end}}
<label for="description">Description</label><textarea id="description" name="description" required>
{{.Report.Description}}</textarea>
<label for="steps">Steps to reproduce</label><textarea id="steps" name="steps">
{{.Report.Steps}}</textarea>
<label for="additional">Additional information</label><textarea id="additional" name="additional">
{{.Report.Additional}}</textarea>
<button type="submit">Submit issue</button>
</form></main></body></html>`))

var reportRefusalTemplate = template.Must(template.New("report-refusal").Parse(`<!doctype html>
<html lang="en"><title>Report issue · MantisBT</title><main><h1>Report issue</h1><p role="alert" data-error-code="{{.Code}}">{{.Message}}</p></main></html>`))

// AttachReporting wires the Issues operation into the web adapter before the server starts.
func (s *Server) AttachReporting(service *issues.Reporting) error {
	handler := &reportHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.reports = handler
	return nil
}

// UR-265-0 and SR-321-0
func (s *Server) report(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.sessions.Actor(requestSession(r))
	if !ok {
		reportRefusal(w, http.StatusUnauthorized, "session_required", "Sign in to report an issue.")
		return
	}
	session := requestSession(r)
	switch {
	case r.Method == http.MethodGet && r.URL.EscapedPath() == "/workspace/issues/new":
		s.reports.open(w, r, actor, session)
	case r.Method == http.MethodPost && r.URL.EscapedPath() == "/workspace/issues":
		s.reports.submit(w, r, actor, session)
	default:
		if r.URL.EscapedPath() == "/workspace/issues/new" {
			methodNotAllowed(w, "GET")
		} else {
			methodNotAllowed(w, "POST")
		}
	}
}

func (h *reportHandler) open(w http.ResponseWriter, r *http.Request, actor, session string) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values["project"]) != 1 || !issues.ValidID(values.Get("project")) {
		badReport(w)
		return
	}
	project, err := h.service.Open(r.Context(), actor, values.Get("project"))
	if err != nil {
		reportFailure(w, err)
		return
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		reportFailure(w, err)
		return
	}
	key := base64.RawURLEncoding.EncodeToString(nonce[:])
	token := h.sign("form", actor, session, project.ID, "")
	signature := h.sign("submission", actor, session, project.ID, key)
	renderReport(w, http.StatusOK, reportView{Project: project, Token: token, Key: key + "." + signature})
}

func (h *reportHandler) submit(w http.ResponseWriter, r *http.Request, actor, session string) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		reportRefusal(w, http.StatusUnsupportedMediaType, "unsupported_form", "Submit the issue report form.")
		return
	}
	if r.Body == nil {
		badReport(w)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxReportBytes+1))
	if len(body) > maxReportBytes {
		reportRefusal(w, http.StatusRequestEntityTooLarge, "report_too_large", "This report is too large to submit.")
		return
	}
	form, parseErr := url.ParseQuery(string(body))
	if err != nil || parseErr != nil || r.URL.RawQuery != "" || r.URL.ForceQuery || !reportFields(form) ||
		!issues.ValidID(form.Get("project")) || (form.Get("category") != "" && !issues.ValidID(form.Get("category"))) {
		badReport(w)
		return
	}

	projectID := form.Get("project")
	key, signature, present := strings.Cut(form.Get("submission_key"), ".")
	if !present || !signatureValue(key) ||
		!equalSignature(form.Get("form_token"), h.sign("form", actor, session, projectID, "")) ||
		!equalSignature(signature, h.sign("submission", actor, session, projectID, key)) {
		reportRefusal(w, http.StatusForbidden, "invalid_form_token", "Reopen the report form and try again.")
		return
	}
	report := issues.Report{Project: projectID, Category: form.Get("category"), Summary: form.Get("summary"),
		Description: form.Get("description"), Steps: form.Get("steps"), Additional: form.Get("additional")}
	id, project, invalid, err := h.service.Submit(r.Context(), actor, key, report)
	if err != nil {
		reportFailure(w, err)
		return
	}
	if len(invalid) != 0 {
		renderReport(w, http.StatusUnprocessableEntity, reportView{
			Project: project, Report: report, Token: form.Get("form_token"), Key: form.Get("submission_key"), Errors: invalid,
		})
		return
	}
	location := workspacePath + "?project=" + url.QueryEscape(projectID) + "&issue=" + url.QueryEscape(id)
	http.Redirect(w, r, location, http.StatusSeeOther)
}

func reportFields(form url.Values) bool {
	for field, values := range form {
		switch field {
		case "project", "category", "summary", "description", "steps", "additional", "form_token", "submission_key":
			if !validField(values) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (h *reportHandler) sign(purpose, actor, session, project, key string) string {
	scope, _ := json.Marshal([5]string{purpose, actor, session, project, key})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func signatureValue(value string) bool {
	if len(value) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}

func equalSignature(value, expected string) bool {
	return signatureValue(value) && hmac.Equal([]byte(value), []byte(expected))
}

func badReport(w http.ResponseWriter) {
	reportRefusal(w, http.StatusBadRequest, "invalid_report", "The submitted form could not be read.")
}

func reportFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrProjectUnavailable):
		reportRefusal(w, http.StatusForbidden, "report_forbidden", "You cannot report an issue in this project.")
	case errors.Is(err, issues.ErrSubmissionConflict):
		reportRefusal(w, http.StatusConflict, "submission_conflict", "This form was already submitted. Open a new report.")
	default:
		reportRefusal(w, http.StatusInternalServerError, "issue_save_failed", "The issue was not saved. Try again.")
	}
}

func renderReport(w http.ResponseWriter, status int, view reportView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = reportTemplate.Execute(w, view)
}

func reportRefusal(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = reportRefusalTemplate.Execute(w, issues.FieldError{Code: code, Message: message})
}
