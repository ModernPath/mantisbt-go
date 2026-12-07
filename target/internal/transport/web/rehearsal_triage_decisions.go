package web

import (
	"errors"
	"net/http"
	"strings"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/triage"
)

type triageDecisionForm struct {
	URL, ActionID, Token string
}

type triageDecisionRoute struct {
	runID, actionID string
	choice          triage.DecisionChoice
}

func parseTriageDecisionRoute(path string) (triageDecisionRoute, bool) {
	runID, rest, found := strings.Cut(path, "/")
	if !found {
		return triageDecisionRoute{}, false
	}
	if rest == "dismiss" {
		return triageDecisionRoute{runID: runID, choice: triage.DismissProposal}, true
	}
	if actionPath, found := strings.CutPrefix(rest, "actions/"); found {
		if actionID, found := strings.CutSuffix(actionPath, "/apply"); found {
			return triageDecisionRoute{runID: runID, actionID: actionID, choice: triage.ApproveDuplicate}, true
		}
	}
	return triageDecisionRoute{}, false
}

func (h *triageRunHandler) decisionForm(actor, session, runID, actionID string, choice triage.DecisionChoice) *triageDecisionForm {
	actionURL := triageStatusPrefix + runID + "/dismiss"
	if choice == triage.ApproveDuplicate {
		actionURL = triageStatusPrefix + runID + "/actions/" + actionID + "/apply"
	}
	return &triageDecisionForm{URL: actionURL, ActionID: actionID, Token: h.signDecision(actor, session, runID, actionID, choice)}
}

func (h *triageRunHandler) signDecision(actor, session, runID, actionID string, choice triage.DecisionChoice) string {
	return signVersionedMutation(&h.secret, "workspace.triage.decision."+string(choice), actor, session, runID, actionID, 0)
}

func (s *Server) rehearsalTriageDecision(w http.ResponseWriter, r *http.Request, route triageDecisionRoute) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !id.IsCanonical(route.runID) || (route.choice == triage.ApproveDuplicate && !id.IsCanonical(route.actionID)) {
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
		switch field {
		case "action_id", "form_token", "confirm":
		default:
			writeIssueError(w, http.StatusBadRequest, invalidTriageForm)
			return
		}
	}
	actionID := form.Get("action_id")
	if len(form["action_id"]) != 1 || !id.IsCanonical(actionID) ||
		(route.choice == triage.ApproveDuplicate && actionID != route.actionID) ||
		len(form["form_token"]) != 1 || !equalSignature(form.Get("form_token"),
		s.triageRuns.signDecision(actor, session, route.runID, actionID, route.choice)) {
		triageRunFailure(w, triage.ErrUnavailable)
		return
	}
	if len(form["confirm"]) != 1 || form.Get("confirm") != string(route.choice) {
		writeIssueError(w, http.StatusUnprocessableEntity, "confirmation_required")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	view, err := s.triageRuns.service.Decide(r.Context(), actor, triage.DecisionDraft{
		RunID: route.runID, ActionID: actionID, Choice: route.choice,
	})
	if errors.Is(err, triage.ErrStale) || errors.Is(err, triage.ErrDecisionConflict) {
		writeTriageDecisionConflict(w, r)
		return
	}
	if err != nil {
		triageRunFailure(w, err)
		return
	}
	expectedStatus := triage.RunDismissed
	if route.choice == triage.ApproveDuplicate {
		expectedStatus = triage.RunApplied
	}
	if view.ID != route.runID || view.Status != expectedStatus || (view.ActionID != "" && view.ActionID != actionID) {
		triageRunFailure(w, errInvalidTriageProjection)
		return
	}
	s.triageRuns.writeRun(w, r, http.StatusSeeOther, view, actor, session)
}

func writeTriageDecisionConflict(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept")
	if wantsTriageJSON(r.Header.Values("Accept")) {
		writeIssueError(w, http.StatusConflict, "triage_decision_conflict")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	_ = triageStatusTemplate.Execute(w, triageStatusPage{
		Status: triage.RunStale, Message: "This review cannot be decided in its current state.",
	})
}
