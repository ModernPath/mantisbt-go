package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/reporting"
	"mantisbtmodern.local/pilot/internal/triage"
)

const (
	triageRequestSuffix = "/triage-runs"
	triageStatusPrefix  = "/workspace/api/triage-runs/"
	invalidTriageForm   = "invalid_triage_form"
)

type RehearsalTriageService interface {
	Request(context.Context, string, string, string) (triage.RunView, error)
	Get(context.Context, string, string) (triage.RunView, error)
	CanRequest(context.Context, string, string) (bool, error)
	Decide(context.Context, string, triage.DecisionDraft) (triage.RunView, error)
}

type triageRunHandler struct {
	service RehearsalTriageService
	secret  [32]byte
}

type triageReviewForm struct {
	Action, Key, Token string
}

type triageStatusPage struct {
	Status                                             triage.RunStatus
	Message, ReloadURL, SourceURL, OriginalURL, Reason string
	Apply, Dismiss                                     *triageDecisionForm
}

var triageStatusTemplate = template.Must(template.New("triage-run").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>AI review · MantisBT</title>
<style>
:root { color-scheme: light; font-family: system-ui, sans-serif; color: #172a3a; background: #f3f7fa; }
body { margin: 0; padding: 2rem 1rem; }
main { max-width: 39rem; margin: auto; padding: 1.5rem 1.75rem; background: #fff; border: 1px solid #d5e0e8; border-radius: 0.75rem; }
h1 { margin: 0 0 1.15rem; font-size: 1.65rem; }
p { line-height: 1.55; }
[role="status"] { font-weight: 650; color: #25495a; }
a { color: #086775; text-underline-offset: 0.15rem; }
a:focus-visible { outline: 2px solid #086775; outline-offset: 3px; }
[data-triage-original-link] { display: inline-block; padding: 0.55rem 0.8rem; color: #fff; background: #086775; border-radius: 0.4rem; }
#triage-apply-form, #triage-dismiss-form { margin: 1rem 0; }
form button { border: 1px solid #086775; border-radius: 0.4rem; background: #fff; color: #086775; font: inherit; padding: 0.55rem 0.8rem; }
#triage-apply-form button { background: #086775; color: #fff; }
form button:focus-visible { outline: 2px solid #086775; outline-offset: 3px; }
</style></head>
<body><main id="triage-run" data-triage-status="{{.Status}}">
<h1>AI review</h1>
<p role="status">{{.Message}}</p>
{{if .Reason}}<p>{{.Reason}}</p>{{end}}
{{if .OriginalURL}}<p><a data-triage-original-link href="{{.OriginalURL}}">Open original issue</a></p>{{end}}
{{with .Apply}}<form id="triage-apply-form" action="{{.URL}}" method="post" aria-describedby="triage-apply-confirmation">
<p id="triage-apply-confirmation">Confirm the duplicate link to the original shown above.</p>
<input type="hidden" name="action_id" value="{{.ActionID}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<button type="submit" name="confirm" value="apply">Link this issue as duplicate of original</button>
</form>{{end}}
{{with .Dismiss}}<form id="triage-dismiss-form" action="{{.URL}}" method="post">
<input type="hidden" name="action_id" value="{{.ActionID}}">
<input type="hidden" name="form_token" value="{{.Token}}">
<button type="submit" name="confirm" value="dismiss">Dismiss suggestion</button>
</form>{{end}}
{{if .ReloadURL}}<p><a data-triage-reload href="{{.ReloadURL}}">Check status</a></p>{{end}}
{{if .SourceURL}}<p><a data-triage-source-link href="{{.SourceURL}}">Back to issue</a></p>{{end}}
</main></body></html>`))

func (s *Server) AttachRehearsalTriage(service RehearsalTriageService) error {
	handler := &triageRunHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.triageRuns = handler
	return nil
}

func (h *triageRunHandler) form(ctx context.Context, actor, session, issue string) *triageReviewForm {
	eligible, err := h.service.CanRequest(ctx, actor, issue)
	if err != nil || !eligible {
		return nil
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil
	}
	nonce[6] = (nonce[6] & 0x0f) | 0x40
	nonce[8] = (nonce[8] & 0x3f) | 0x80
	key := fmt.Sprintf("%x-%x-%x-%x-%x", nonce[:4], nonce[4:6], nonce[6:8], nonce[8:10], nonce[10:])
	return &triageReviewForm{
		Action: issueDetailPath + issue + triageRequestSuffix, Key: key, Token: h.sign(actor, session, issue, key),
	}
}

func (h *triageRunHandler) sign(actor, session, issue, key string) string {
	return signVersionedMutation(&h.secret, "workspace.triage.request", actor, session, issue, key, 0)
}

func (s *Server) routeRehearsalTriage(w http.ResponseWriter, r *http.Request) bool {
	rawPath, _, _ := strings.Cut(r.RequestURI, "?")
	if runID, found := strings.CutPrefix(rawPath, triageStatusPrefix); found {
		if route, ok := parseTriageDecisionRoute(runID); ok {
			s.rehearsalTriageDecision(w, r, route)
		} else {
			s.rehearsalTriageRun(w, r, runID)
		}
		return true
	}
	if issuePath, found := strings.CutSuffix(rawPath, triageRequestSuffix); found {
		if issue, ok := issueDetailSegment(issuePath); ok {
			s.requestRehearsalTriageRun(w, r, issue)
			return true
		}
	}
	return false
}

func (s *Server) requestRehearsalTriageRun(w http.ResponseWriter, r *http.Request, issue string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !id.IsCanonical(issue) {
		triageRunFailure(w, triage.ErrUnavailable)
		return
	}
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	form, ok := s.readVersionedMutationForm(w, r, invalidTriageForm, "triage_form_too_large")
	if !ok {
		return
	}
	for field := range form {
		if field != "request_key" && field != "form_token" {
			writeIssueError(w, http.StatusBadRequest, invalidTriageForm)
			return
		}
	}
	key := form.Get("request_key")
	if len(form["request_key"]) != 1 || !id.IsCanonical(key) ||
		len(form["form_token"]) != 1 || !equalSignature(form.Get("form_token"), s.triageRuns.sign(actor, session, issue, key)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	view, err := s.triageRuns.service.Request(r.Context(), actor, issue, key)
	if err != nil {
		triageRunFailure(w, err)
		return
	}
	if view.SourceIssue != "" && view.SourceIssue != issue {
		triageRunFailure(w, errInvalidTriageProjection)
		return
	}
	s.triageRuns.writeRun(w, r, http.StatusAccepted, view, actor, session)
}

func (s *Server) rehearsalTriageRun(w http.ResponseWriter, r *http.Request, runID string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !id.IsCanonical(runID) {
		triageRunFailure(w, triage.ErrUnavailable)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, invalidTriageForm)
		return
	}
	view, err := s.triageRuns.service.Get(r.Context(), actor, runID)
	if err != nil {
		triageRunFailure(w, err)
		return
	}
	if view.ID != runID {
		triageRunFailure(w, errInvalidTriageProjection)
		return
	}
	s.triageRuns.writeRun(w, r, http.StatusOK, view, actor, session)
}

var errInvalidTriageProjection = errors.New("invalid triage run projection")

func (h *triageRunHandler) writeRun(w http.ResponseWriter, r *http.Request, status int, view triage.RunView, actor, session string) {
	if !id.IsCanonical(view.ID) || ((view.SourceIssue != "" || view.SourceProject != "") &&
		(!id.IsCanonical(view.SourceIssue) || !id.IsCanonical(view.SourceProject))) {
		triageRunFailure(w, errInvalidTriageProjection)
		return
	}
	page := triageStatusPage{Status: view.Status}
	if view.SourceIssue != "" {
		page.SourceURL = queueURL(reporting.Request{Project: view.SourceProject}, 0, view.SourceIssue)
	}
	switch view.Status {
	case triage.RunPending, triage.RunWorking:
		view.Status, page.Status = triage.RunPending, triage.RunPending
		page.Message = "Your review is in progress."
		page.ReloadURL = triageStatusPrefix + view.ID
	case triage.RunProposal:
		if !validTriageOriginal(view) || view.Reason != "similar_failure" ||
			(view.ActionID != "" && !id.IsCanonical(view.ActionID)) {
			triageRunFailure(w, errInvalidTriageProjection)
			return
		}
		page.Message = "Possible duplicate"
		page.Reason = "The original issue describes a similar failure."
		page.OriginalURL = queueURL(reporting.Request{Project: view.OriginalProject}, 0, view.OriginalIssue)
		if r.Method == http.MethodGet && view.ActionID != "" {
			page.Apply = h.decisionForm(actor, session, view.ID, view.ActionID, triage.ApproveDuplicate)
			page.Dismiss = h.decisionForm(actor, session, view.ID, view.ActionID, triage.DismissProposal)
		}
	case triage.RunApplied:
		page.Message = "Duplicate relationship added."
		if view.OriginalIssue != "" || view.OriginalProject != "" {
			if !validTriageOriginal(view) {
				triageRunFailure(w, errInvalidTriageProjection)
				return
			}
			page.OriginalURL = queueURL(reporting.Request{Project: view.OriginalProject}, 0, view.OriginalIssue)
		}
	case triage.RunDismissed:
		page.Message = "Suggestion dismissed."
	case triage.RunNoMatch:
		page.Message = "No matching issue was found."
	case triage.RunFailed:
		page.Message = "The review could not finish. You can start a new review from the issue."
	case triage.RunStale:
		page.Message = "The review is no longer current."
	default:
		triageRunFailure(w, errInvalidTriageProjection)
		return
	}
	if view.Status != triage.RunProposal {
		view.ActionID, view.Reason = "", ""
		if view.Status != triage.RunApplied {
			view.OriginalIssue, view.OriginalProject = "", ""
		}
	}
	asJSON := wantsTriageJSON(r.Header.Values("Accept"))
	w.Header().Add("Vary", "Accept")
	if status == http.StatusSeeOther {
		location := triageStatusPrefix + view.ID
		if !asJSON {
			http.Redirect(w, r, location, status)
			return
		}
		w.Header().Set("Location", location)
		status = http.StatusOK
	} else if status == http.StatusAccepted {
		w.Header().Set("Location", triageStatusPrefix+view.ID)
	}
	if asJSON {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(view)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = triageStatusTemplate.Execute(w, page)
}

func validTriageOriginal(view triage.RunView) bool {
	return view.SourceIssue != "" && id.IsCanonical(view.OriginalIssue) && view.OriginalIssue != view.SourceIssue &&
		id.IsCanonical(view.OriginalProject) && view.OriginalProject == view.SourceProject
}

func wantsTriageJSON(accepts []string) bool {
	for _, header := range accepts {
		for _, value := range strings.Split(header, ",") {
			media, params, err := mime.ParseMediaType(value)
			if err != nil || media != "application/json" {
				continue
			}
			if raw, present := params["q"]; present {
				quality, err := strconv.ParseFloat(raw, 64)
				if err != nil || !(quality > 0 && quality <= 1) {
					continue
				}
			}
			return true
		}
	}
	return false
}

func triageRunFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, triage.ErrUnavailable), errors.Is(err, triage.ErrStale):
		writeIssueError(w, http.StatusNotFound, "triage_unavailable")
	case errors.Is(err, triage.ErrReviewLimit):
		writeIssueError(w, http.StatusTooManyRequests, "triage_review_limit")
	case errors.Is(err, triage.ErrInvalidRequest):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_triage_request")
	default:
		writeIssueError(w, http.StatusInternalServerError, "triage_unavailable")
	}
}
