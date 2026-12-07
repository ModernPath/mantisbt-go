package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/triage"
)

const triageActionID = "d32f5bad-9800-5350-b2cd-6f9beb4cff38"

func TestRehearsalTriageDecisionTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	const statusURL = "/workspace/api/triage-runs/" + triageRunID
	const applyURL = statusURL + "/actions/" + triageActionID + "/apply"
	const dismissURL = statusURL + "/dismiss"
	service := &recordingTriageRuns{view: triage.RunView{
		ID: triageRunID, Status: triage.RunProposal, ActionID: triageActionID,
		SourceIssue: triageSourceID, SourceProject: pilotProject,
		OriginalIssue: triageOriginalID, OriginalProject: pilotProject, Reason: "similar_failure",
	}}
	if err := server.AttachRehearsalTriage(service); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, session, accept string, change func(*http.Request)) *httptest.ResponseRecorder {
		return visit(server, method, path, body, session, func(r *http.Request) {
			r.RequestURI = path
			r.Header.Set("Accept", accept)
			if change != nil {
				change(r)
			}
		})
	}
	read := func() *httptest.ResponseRecorder {
		return request(http.MethodGet, statusURL, "", session, "", nil)
	}
	proposal := read()
	expectResponse(t, proposal, http.StatusOK, "")
	findForm := func(formID, action, confirm, label string) url.Values {
		t.Helper()
		form := regexp.MustCompile(`(?s)<form id="` + formID + `".*?</form>`).FindString(proposal.Body.String())
		for _, expected := range []string{
			`action="` + action + `"`, `name="confirm" value="` + confirm + `"`, label,
		} {
			expectWorkspaceText(t, form, expected)
		}
		fields := url.Values{"confirm": {confirm}}
		for _, name := range []string{"action_id", "form_token"} {
			hidden := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(form)
			if len(hidden) != 2 {
				t.Fatalf("form missing %s", name)
			}
			fields.Set(name, hidden[1])
		}
		return fields
	}
	apply := findForm("triage-apply-form", applyURL, "apply", "Link this issue as duplicate of original")
	dismiss := findForm("triage-dismiss-form", dismissURL, "dismiss", "Dismiss suggestion")
	expectResponse(t, request(http.MethodGet, applyURL, "", session, "", nil), http.StatusMethodNotAllowed, "")
	expectResponse(t, request(http.MethodGet, dismissURL, "", session, "", nil), http.StatusMethodNotAllowed, "")
	expectResponse(t, request(http.MethodPost, applyURL, apply.Encode(), "", "", nil), http.StatusUnauthorized, "")
	expectResponse(t, request(http.MethodPost, applyURL, apply.Encode(), session, "", func(r *http.Request) {
		r.Header.Add("Origin", testOrigin)
	}), http.StatusForbidden, "")
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	expectResponse(t, request(http.MethodPost, applyURL, apply.Encode(), otherSession, "", nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodPost, strings.Replace(applyURL, triageActionID, triageOriginalID, 1),
		apply.Encode(), session, "", nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodPost, dismissURL, apply.Encode(), session, "", nil), http.StatusNotFound, "")
	expectResponse(t, request(http.MethodPost, dismissURL, dismiss.Encode()+"&surprise=extra", session, "", nil), http.StatusBadRequest, "")
	apply.Del("confirm")
	expectResponse(t, request(http.MethodPost, applyURL, apply.Encode(), session, "", nil), http.StatusUnprocessableEntity, "")
	apply.Set("confirm", "apply")
	if len(service.decisions) != 0 {
		t.Fatal("GET or invalid requests reached decision service")
	}
	for _, issueErr := range []error{triage.ErrStale, triage.ErrDecisionConflict} {
		service.decisionErr = issueErr
		refusal := request(http.MethodPost, applyURL, apply.Encode(), session, "", nil)
		expectResponse(t, refusal, http.StatusConflict, "")
		if strings.Contains(refusal.Body.String(), triageOriginalID) || strings.Contains(refusal.Body.String(), triageSourceID) {
			t.Fatal("decision refusal disclosed issue references")
		}
	}
	service.decisionErr = nil
	expectResponse(t, request(http.MethodPost, applyURL, apply.Encode(), session, "", nil), http.StatusSeeOther, statusURL)
	actor, _ := server.sessions.Actor(session)
	if service.decisionActor != actor || service.decisions[len(service.decisions)-1] != (triage.DecisionDraft{
		RunID: triageRunID, ActionID: triageActionID, Choice: triage.ApproveDuplicate,
	}) {
		t.Fatal("action handler did not preserve the agreed scope")
	}
	receipt := read()
	expectResponse(t, receipt, http.StatusOK, "")
	expectWorkspaceText(t, receipt.Body.String(), `data-triage-status="applied"`)
	expectWorkspaceText(t, receipt.Body.String(), `data-triage-original-link`)
	if strings.Contains(receipt.Body.String(), `id="triage-apply-form"`) || strings.Contains(receipt.Body.String(), `id="triage-dismiss-form"`) {
		t.Fatal("terminal receipt shows decision controls")
	}

	service.decisionErr = triage.ErrDecisionConflict
	expectResponse(t, request(http.MethodPost, dismissURL, dismiss.Encode(), session, "", nil), http.StatusConflict, "")
	service.decisionErr = nil
	// Exercise the transport for a separate, still-undecided result.
	service.view.Status = triage.RunProposal
	dismissed := request(http.MethodPost, dismissURL, dismiss.Encode(), session, "application/json", nil)
	expectResponse(t, dismissed, http.StatusOK, statusURL)
	var got triage.RunView
	if err := json.Unmarshal(dismissed.Body.Bytes(), &got); err != nil || got.Status != triage.RunDismissed {
		t.Fatal("dismissal receipt is not a JSON terminal projection")
	}
	expectWorkspaceText(t, read().Body.String(), `data-triage-status="dismissed"`)
}
