package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
	"mantisbtmodern.local/pilot/internal/triage"
)

const triageSourceID = "9eb5b146-8615-509d-8fe1-09cf5f48f693"
const triageOriginalID = "b874a831-b887-5c0a-b04f-df9546335696"
const triageRunID = "c1322517-f5d6-5597-b9ca-841d242e8634"

type recordingTriageRuns struct {
	view                               triage.RunView
	requests                           [][3]string
	gets                               [][2]string
	requestErr, getErr, eligibilityErr error
	eligible                           bool
	decisions                          []triage.DecisionDraft
	decisionActor                      string
	decisionErr                        error
}

func (r *recordingTriageRuns) Request(_ context.Context, actor, issueID, key string) (triage.RunView, error) {
	r.requests = append(r.requests, [3]string{actor, issueID, key})
	return r.view, r.requestErr
}

func (r *recordingTriageRuns) Get(_ context.Context, actor, runID string) (triage.RunView, error) {
	r.gets = append(r.gets, [2]string{actor, runID})
	return r.view, r.getErr
}

func (r *recordingTriageRuns) CanRequest(context.Context, string, string) (bool, error) {
	return r.eligible, r.eligibilityErr
}

func (r *recordingTriageRuns) Decide(_ context.Context, actor string, draft triage.DecisionDraft) (triage.RunView, error) {
	r.decisionActor = actor
	r.decisions = append(r.decisions, draft)
	if r.decisionErr != nil {
		return triage.RunView{}, r.decisionErr
	}
	if draft.Choice == triage.ApproveDuplicate {
		r.view.Status = triage.RunApplied
	} else {
		r.view.Status = triage.RunDismissed
	}
	return r.view, nil
}

func TestRehearsalTriageRunTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	queue := &queueFixture{data: reporting.Queue{
		Details: &issues.Details{ID: triageSourceID, Project: issues.IssueProject{ID: pilotProject}, Summary: "Review source"},
	}}
	server.AttachQueue(queue)
	const workspace = "/workspace?issue=" + triageSourceID
	const requestEndpoint = issueDetailPath + triageSourceID + "/triage-runs"
	const statusEndpoint = "/workspace/api/triage-runs/" + triageRunID
	request := func(method, path, body, session, accept string, change func(*http.Request)) *httptest.ResponseRecorder {
		return visit(server, method, path, body, session, func(r *http.Request) {
			r.RequestURI = path
			if accept != "" {
				r.Header.Set("Accept", accept)
			}
			if change != nil {
				change(r)
			}
		})
	}
	expectResponse(t, request(http.MethodPost, requestEndpoint, "", session, "", nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodGet, statusEndpoint, "", session, "", nil), http.StatusNotFound, "")
	service := &recordingTriageRuns{
		view: triage.RunView{ID: triageRunID, Status: triage.RunPending, SourceIssue: triageSourceID, SourceProject: pilotProject},
	}
	if err := server.AttachRehearsalTriage(service); err != nil {
		t.Fatal(err)
	}
	for _, eligibilityErr := range []error{nil, triage.ErrUnavailable, triage.ErrProvider} {
		service.eligibilityErr = eligibilityErr
		page := request(http.MethodGet, workspace, "", session, "", nil)
		expectResponse(t, page, http.StatusOK, "")
		if strings.Contains(page.Body.String(), "triage-review-form") {
			t.Fatal("review form shown for denied or unavailable eligibility")
		}
	}
	service.eligible, service.eligibilityErr = true, nil
	findForm := func() url.Values {
		t.Helper()
		page := request(http.MethodGet, workspace, "", session, "", nil)
		expectResponse(t, page, http.StatusOK, "")
		form := regexp.MustCompile(`(?s)<form id="triage-review-form".*?</form>`).FindString(page.Body.String())
		for _, expected := range []string{`action="` + requestEndpoint + `"`, ">Review with AI"} {
			expectWorkspaceText(t, form, expected)
		}
		fields := url.Values{}
		for _, name := range []string{"request_key", "form_token"} {
			hidden := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(form)
			if len(hidden) != 2 {
				t.Fatalf("form missing %s", name)
			}
			fields.Set(name, hidden[1])
		}
		if !id.IsCanonical(fields.Get("request_key")) {
			t.Fatal("review request key is not a canonical UUID")
		}
		return fields
	}
	form, other := findForm(), findForm()
	if form.Get("request_key") == other.Get("request_key") {
		t.Fatal("different rendered views shared the same request key")
	}
	expectResponse(t, request(http.MethodPost, requestEndpoint, form.Encode(), "", "", nil), http.StatusUnauthorized, "")
	expectResponse(t, request(http.MethodGet, statusEndpoint, "", "", "", nil), http.StatusUnauthorized, "")
	expectResponse(t, request(http.MethodPost, requestEndpoint, form.Encode(), session, "", func(r *http.Request) {
		r.Header.Del("Origin")
	}), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, strings.Replace(requestEndpoint, triageSourceID, triageOriginalID, 1),
		form.Encode(), session, "", nil), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodPost, requestEndpoint, form.Encode(), session, "", func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
	}), http.StatusUnsupportedMediaType, "")
	other.Set("form_token", form.Get("form_token"))
	expectResponse(t, request(http.MethodPost, requestEndpoint, other.Encode(), session, "", nil), http.StatusForbidden, "")
	expectResponse(t, request(http.MethodGet, statusEndpoint+"?", "", session, "", nil), http.StatusBadRequest, "")
	expectResponse(t, request(http.MethodDelete, statusEndpoint, "", session, "", nil), http.StatusMethodNotAllowed, "")
	expectResponse(t, request(http.MethodGet, requestEndpoint, "", session, "", nil), http.StatusMethodNotAllowed, "")
	if len(service.requests) != 0 || len(service.gets) != 0 {
		t.Fatal("refused route reached service")
	}
	post := request(http.MethodPost, requestEndpoint, form.Encode(), session, "", nil)
	expectResponse(t, post, http.StatusAccepted, statusEndpoint)
	for _, expected := range []string{`id="triage-run"`, `data-triage-status="pending"`,
		`data-triage-reload href="` + statusEndpoint + `"`, `data-triage-source-link`} {
		expectWorkspaceText(t, post.Body.String(), expected)
	}
	receipt := request(http.MethodPost, requestEndpoint, form.Encode(), session, "application/json", nil)
	expectResponse(t, receipt, http.StatusAccepted, statusEndpoint)
	var jsonView triage.RunView
	if err := json.Unmarshal(receipt.Body.Bytes(), &jsonView); err != nil || jsonView.ID != triageRunID ||
		jsonView.Status != triage.RunPending || jsonView.SourceIssue != triageSourceID ||
		receipt.Header().Get("Content-Type") != "application/json" || receipt.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the JSON replay response did not preserve the run and scope")
	}
	actor, _ := server.sessions.Actor(session)
	if service.requests[0] != ([3]string{actor, triageSourceID, form.Get("request_key")}) || service.requests[0] != service.requests[1] {
		t.Fatal("exact replay did not use the same verified request key")
	}
	service.view.Status = triage.RunProposal
	service.view.OriginalIssue, service.view.OriginalProject = triageOriginalID, pilotProject
	service.view.Reason = "similar_failure"
	view := request(http.MethodGet, statusEndpoint, "", session, "", nil)
	expectResponse(t, view, http.StatusOK, "")
	for _, expected := range []string{`data-triage-status="proposal"`, `data-triage-original-link`,
		"Open original issue", triageOriginalID} {
		expectWorkspaceText(t, view.Body.String(), expected)
	}
	service.view.Status, service.view.SourceIssue, service.view.SourceProject = triage.RunStale, "", ""
	view = request(http.MethodGet, statusEndpoint, "", session, "application/json", nil)
	expectResponse(t, view, http.StatusOK, "")
	if strings.Contains(view.Body.String(), triageOriginalID) || strings.Contains(view.Body.String(), "similar_failure") {
		t.Fatal("stale projection exposed prior evidence")
	}
	for _, item := range []struct {
		status triage.RunStatus
		marker string
	}{
		{triage.RunWorking, "Your review is in progress."},
		{triage.RunFailed, "You can start a new review"},
		{triage.RunNoMatch, "No matching issue was found."},
	} {
		service.view.Status = item.status
		view = request(http.MethodGet, statusEndpoint, "", session, "application/json;q=0, text/html", nil)
		expectResponse(t, view, http.StatusOK, "")
		expectWorkspaceText(t, view.Body.String(), item.marker)
		if strings.Contains(view.Body.String(), triageOriginalID) || strings.Contains(view.Body.String(), "similar_failure") {
			t.Fatal("non-proposal inherited the old original issue or reason")
		}
	}
	service.getErr = triage.ErrUnavailable
	expectResponse(t, request(http.MethodGet, statusEndpoint, "", session, "", nil), http.StatusNotFound, "")
	service.requestErr = triage.ErrReviewLimit
	expectResponse(t, request(http.MethodPost, requestEndpoint, form.Encode(), session, "", nil), http.StatusTooManyRequests, "")
}
