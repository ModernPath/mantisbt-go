package web

import (
	"context"
	"crypto/rand"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	relationshipsSuffix       = "/relationships"
	relationshipRemovalSuffix = "/delete"
	invalidRelationshipForm   = "invalid_relationship_form"
	relationshipFormTooLarge  = "relationship_form_too_large"
)

type RehearsalRelationshipService interface {
	ReadRelationshipRemoval(context.Context, string, string, string) (issues.RelationshipView, error)
	SaveRelationship(context.Context, string, issues.RelationshipDraft) (issues.RelationshipView, error)
	RemoveRelationship(context.Context, string, issues.RelationshipRemovalDraft) (issues.RelationshipView, error)
}

type relationshipHandler struct {
	service RehearsalRelationshipService
	secret  [32]byte
}

type relationshipRoute struct {
	issue, relationshipID string
	confirmation          bool
}

type relationshipRow struct {
	ID, Label, PeerSummary, PeerURL, RemoveURL string
}

type relationshipPanelView struct {
	Action, FormToken string
	Links             []relationshipRow
	History           []relationshipActivityView
}

type relationshipActivityView struct {
	ID, Action, Change, Actor, PeerSummary, PeerURL, Time, TimeISO string
}

type relationshipRemovalForm struct {
	Action, CancelURL, FormToken, Label, PeerSummary string
	Version                                          int64
}

var relationshipLabels = [...]string{
	issues.RelationshipDuplicateOf:  "Duplicate of",
	issues.RelationshipRelated:      "Related to",
	issues.RelationshipParentOf:     "Parent of",
	issues.RelationshipChildOf:      "Child of",
	issues.RelationshipHasDuplicate: "Has duplicate",
}

var relationshipRemoveTemplate = template.Must(template.New("relationship-remove").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Remove relationship · MantisBT</title></head>
<body><main><h1 id="relationship-remove-heading">Remove relationship</h1>
<p id="relationship-remove-description">Remove the relationship <strong>{{.Label}} {{.PeerSummary}}</strong>?</p>
<form id="relationship-remove-form" action="{{.Action}}" method="post" aria-labelledby="relationship-remove-heading" aria-describedby="relationship-remove-description">
<input type="hidden" name="form_token" value="{{.FormToken}}">
<input type="hidden" name="version" value="{{.Version}}">
<button type="submit" name="confirm" value="remove">Remove relationship</button>
<a href="{{.CancelURL}}">Cancel</a>
</form></main></body></html>`))

func (s *Server) AttachRehearsalRelationships(service RehearsalRelationshipService) error {
	handler := &relationshipHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.relationships = handler
	return nil
}

func relationshipPath(issue string) string {
	return issueDetailPath + issue + relationshipsSuffix
}

func relationshipRemovalPath(issue, relationshipID string) string {
	return relationshipPath(issue) + "/" + relationshipID + relationshipRemovalSuffix
}

func relationshipSegments(rawTarget string) (relationshipRoute, bool) {
	rawPath, _, _ := strings.Cut(rawTarget, "?")
	prefix, rest, found := strings.Cut(rawPath, relationshipsSuffix)
	if !found {
		return relationshipRoute{}, false
	}
	issue, found := issueDetailSegment(prefix)
	if !found {
		return relationshipRoute{}, false
	}
	if rest == "" {
		return relationshipRoute{issue: issue}, true
	}
	segment, found := strings.CutPrefix(rest, "/")
	if !found {
		return relationshipRoute{}, false
	}
	relationshipID, confirmation := strings.CutSuffix(segment, relationshipRemovalSuffix)
	if relationshipID == "" || strings.Contains(relationshipID, "/") {
		return relationshipRoute{}, false
	}
	return relationshipRoute{issue: issue, relationshipID: relationshipID, confirmation: confirmation}, true
}

func relationshipWorkspaceURL(project, issue string) string {
	return queueURL(reporting.Request{Project: project}, 0, issue)
}

func (h *relationshipHandler) panel(actor, session, issue string, panel issues.RelationshipPanel) *relationshipPanelView {
	view := &relationshipPanelView{}
	if panel.MayWrite {
		view.Action = relationshipPath(issue)
		view.FormToken = h.signSave(actor, session, issue)
	}
	for _, link := range panel.Links {
		if !validRelationshipView(link, issue) {
			continue
		}
		row := relationshipRow{
			ID: link.ID, Label: relationshipLabels[link.Kind], PeerSummary: link.PeerSummary,
			PeerURL: relationshipWorkspaceURL(link.PeerProjectID, link.PeerIssueID),
		}
		if panel.MayWrite {
			row.RemoveURL = relationshipRemovalPath(issue, link.ID)
		}
		view.Links = append(view.Links, row)
	}
	for _, activity := range panel.History {
		if !issues.ValidID(activity.RelationshipID) || !issues.ValidID(activity.PeerIssueID) ||
			activity.PeerIssueID == issue || !issues.ValidID(activity.PeerProjectID) {
			continue
		}
		change := relationshipActivityLabel(activity)
		if change == "" {
			continue
		}
		created := activity.CreatedAt.UTC()
		view.History = append(view.History, relationshipActivityView{
			ID: activity.RelationshipID, Action: activity.Action, Change: change, Actor: activity.Actor,
			PeerSummary: activity.PeerSummary, PeerURL: relationshipWorkspaceURL(activity.PeerProjectID, activity.PeerIssueID),
			Time: created.Format("2006-01-02 15:04:05 UTC"), TimeISO: created.Format(time.RFC3339),
		})
	}
	return view
}

func relationshipActivityLabel(activity issues.RelationshipActivity) string {
	previous, next := activity.PreviousKind, activity.NextKind
	switch activity.Action {
	case "add":
		if next != nil && validRelationshipKind(*next) {
			return "Added relationship: " + relationshipLabels[*next]
		}
	case "replace":
		if previous != nil && validRelationshipKind(*previous) && next != nil && validRelationshipKind(*next) {
			return "Changed relationship from " + relationshipLabels[*previous] + " to " + relationshipLabels[*next]
		}
	case "remove":
		if previous != nil && validRelationshipKind(*previous) {
			return "Removed relationship: " + relationshipLabels[*previous]
		}
	}
	return ""
}

func (h *relationshipHandler) signSave(actor, session, issue string) string {
	return signVersionedMutation(&h.secret, "workspace.relationship.save", actor, session, issue, "", 0)
}

func (h *relationshipHandler) signRemove(actor, session, issue, relationshipID string, version int64) string {
	return signVersionedMutation(&h.secret, "workspace.relationship.remove", actor, session, issue, relationshipID, version)
}

func (s *Server) rehearsalRelationship(w http.ResponseWriter, r *http.Request, route relationshipRoute) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if !issues.ValidID(route.issue) || (route.relationshipID != "" && !issues.ValidID(route.relationshipID)) {
		relationshipFailure(w, issues.ErrRelationshipUnavailable)
		return
	}
	switch {
	case route.relationshipID == "":
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		s.saveRehearsalRelationship(w, r, actor, session, route.issue)
	case route.confirmation:
		switch r.Method {
		case http.MethodGet:
			s.renderRelationshipRemoval(w, r, actor, session, route)
		case http.MethodPost:
			s.removeRehearsalRelationship(w, r, actor, session, route)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	default:
		if r.Method != http.MethodDelete {
			methodNotAllowed(w, "DELETE")
			return
		}
		s.removeRehearsalRelationship(w, r, actor, session, route)
	}
}

func (s *Server) saveRehearsalRelationship(w http.ResponseWriter, r *http.Request, actor, session, issue string) {
	form, ok := s.readVersionedMutationForm(w, r, invalidRelationshipForm, relationshipFormTooLarge)
	if !ok {
		return
	}
	if !validRelationshipFields(form, "target_issue_id", "relationship_type", "form_token") {
		writeIssueError(w, http.StatusBadRequest, invalidRelationshipForm)
		return
	}
	if len(form["form_token"]) != 1 || !equalSignature(form.Get("form_token"), s.relationships.signSave(actor, session, issue)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	peer := form.Get("target_issue_id")
	rawKind := form.Get("relationship_type")
	value, err := strconv.Atoi(rawKind)
	kind := issues.RelationshipKind(value)
	if len(form["target_issue_id"]) != 1 || !issues.ValidID(peer) || peer == issue ||
		len(form["relationship_type"]) != 1 || err != nil || strconv.Itoa(value) != rawKind || !validRelationshipKind(kind) {
		relationshipFailure(w, issues.ErrInvalidRelationship)
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	result, err := s.relationships.service.SaveRelationship(r.Context(), actor, issues.RelationshipDraft{
		IssueID: issue, PeerIssueID: peer, Kind: kind,
	})
	if err != nil {
		relationshipFailure(w, err)
		return
	}
	if !validRelationshipView(result, issue) || result.PeerIssueID != peer || result.Kind != kind {
		writeIssueError(w, http.StatusInternalServerError, "relationship_failed")
		return
	}
	http.Redirect(w, r, relationshipWorkspaceURL(result.ProjectID, issue), http.StatusSeeOther)
}

func (s *Server) renderRelationshipRemoval(w http.ResponseWriter, r *http.Request, actor, session string, route relationshipRoute) {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, invalidRelationshipForm)
		return
	}
	state, err := s.relationships.service.ReadRelationshipRemoval(r.Context(), actor, route.issue, route.relationshipID)
	if err != nil {
		relationshipFailure(w, err)
		return
	}
	if !validRelationshipView(state, route.issue) || state.ID != route.relationshipID {
		writeIssueError(w, http.StatusInternalServerError, "relationship_failed")
		return
	}
	form := relationshipRemovalForm{
		Action:    relationshipRemovalPath(route.issue, route.relationshipID),
		CancelURL: relationshipWorkspaceURL(state.ProjectID, route.issue),
		FormToken: s.relationships.signRemove(actor, session, route.issue, route.relationshipID, state.Version),
		Label:     relationshipLabels[state.Kind], PeerSummary: state.PeerSummary, Version: state.Version,
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = relationshipRemoveTemplate.Execute(w, form)
}

func (s *Server) removeRehearsalRelationship(w http.ResponseWriter, r *http.Request, actor, session string, route relationshipRoute) {
	form, ok := s.readVersionedMutationForm(w, r, invalidRelationshipForm, relationshipFormTooLarge)
	if !ok {
		return
	}
	version, ok := versionedFormVersion(form, 1)
	if !ok || !validRelationshipFields(form, "version", "form_token", "confirm") {
		writeIssueError(w, http.StatusBadRequest, invalidRelationshipForm)
		return
	}
	if len(form["form_token"]) != 1 ||
		!equalSignature(form.Get("form_token"), s.relationships.signRemove(actor, session, route.issue, route.relationshipID, version)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if len(form["confirm"]) != 1 || form.Get("confirm") != "remove" {
		writeIssueError(w, http.StatusUnprocessableEntity, "confirmation_required")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}

	result, err := s.relationships.service.RemoveRelationship(r.Context(), actor, issues.RelationshipRemovalDraft{
		IssueID: route.issue, RelationshipID: route.relationshipID, Version: version,
	})
	if err != nil {
		relationshipFailure(w, err)
		return
	}
	if !validRelationshipView(result, route.issue) || result.ID != route.relationshipID {
		writeIssueError(w, http.StatusInternalServerError, "relationship_failed")
		return
	}
	http.Redirect(w, r, relationshipWorkspaceURL(result.ProjectID, route.issue), http.StatusSeeOther)
}

func validRelationshipFields(form url.Values, first, second, third string) bool {
	for field := range form {
		if field != first && field != second && field != third {
			return false
		}
	}
	return true
}

func validRelationshipKind(kind issues.RelationshipKind) bool {
	return int(kind) >= 0 && int(kind) < len(relationshipLabels)
}

func validRelationshipView(view issues.RelationshipView, issue string) bool {
	return view.IssueID == issue && issues.ValidID(view.ID) && issues.ValidID(view.ProjectID) &&
		issues.ValidID(view.PeerIssueID) && view.PeerIssueID != issue && issues.ValidID(view.PeerProjectID) &&
		view.Version > 0 && validRelationshipKind(view.Kind)
}

func relationshipFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrRelationshipUnavailable), errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "relationship_unavailable")
	case errors.Is(err, issues.ErrRelationshipForbidden):
		writeIssueError(w, http.StatusForbidden, "relationship_forbidden")
	case errors.Is(err, issues.ErrRelationshipStale):
		writeIssueError(w, http.StatusConflict, "relationship_stale")
	case errors.Is(err, issues.ErrInvalidRelationship):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_relationship")
	default:
		writeIssueError(w, http.StatusInternalServerError, "relationship_failed")
	}
}
