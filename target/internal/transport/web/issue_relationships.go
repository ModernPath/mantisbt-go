package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/issues"
)

const relationshipProofHeader = "X-Issue-Relationship-Proof"
const relationshipConfirmationLifetime = 5 * time.Minute
const maxRelationshipRequestBytes = 4 << 10

type issueRelationshipHandler struct {
	writer issues.RelationshipWriter
	secret [32]byte
	now    func() time.Time
}

func (s *Server) AttachIssueRelationships(writer issues.RelationshipWriter) error {
	if writer == nil {
		return errors.New("issue relationship service is missing")
	}
	handler := &issueRelationshipHandler{writer: writer, now: time.Now}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.issueRelationships = handler
	return nil
}

func issueRelationshipSegments(rawTarget string) (issueID, edgeID string, confirmation, found bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	rest, inside := strings.CutPrefix(path, issueDetailPath)
	if !inside {
		return "", "", false, false
	}
	issueID, tail, separated := strings.Cut(rest, "/")
	if !separated || issueID == "" {
		return "", "", false, false
	}
	if tail == "relationships" {
		return issueID, "", false, true
	}
	edge, inside := strings.CutPrefix(tail, "relationships/")
	if !inside {
		return "", "", false, false
	}
	edgeID, confirmation = strings.CutSuffix(edge, "/confirmation")
	return issueID, edgeID, confirmation, edgeID != "" && !strings.Contains(edgeID, "/")
}

func issueRelationshipPath(issueID string) string {
	return issueDetailPath + issueID + "/relationships"
}

func relationshipKindLabel(kind int) string {
	switch kind {
	case issues.RelationshipDuplicateOf:
		return "Duplicate of"
	case issues.RelationshipRelated:
		return "Related to"
	case issues.RelationshipParentOf:
		return "Parent of"
	case issues.RelationshipChildOf:
		return "Child of"
	case issues.RelationshipHasDuplicate:
		return "Has duplicate"
	default:
		return ""
	}
}

func (h *issueRelationshipHandler) sign(actor, session, action, path, payload string) string {
	scope, _ := json.Marshal([6]string{"workspace.issue.relationship", actor, session, action, path, payload})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *issueRelationshipHandler) removalProof(actor, session, path string, version int64) string {
	expires := h.now().Add(relationshipConfirmationLifetime).Unix()
	payload := strconv.FormatInt(version, 10) + "." + strconv.FormatInt(expires, 10)
	return payload + "." + h.sign(actor, session, "remove", path, payload)
}

func (h *issueRelationshipHandler) verifyRemovalProof(actor, session, path, proof string) (int64, bool) {
	if len(proof) > 128 {
		return 0, false
	}
	versionText, tail, first := strings.Cut(proof, ".")
	expiresText, signature, second := strings.Cut(tail, ".")
	if !first || !second || !equalSignature(signature, h.sign(actor, session, "remove", path, versionText+"."+expiresText)) {
		return 0, false
	}
	version, versionErr := strconv.ParseInt(versionText, 10, 64)
	expires, expiresErr := strconv.ParseInt(expiresText, 10, 64)
	return version, versionErr == nil && expiresErr == nil && version > 0 && h.now().Unix() < expires
}

// Epic 944 ordinary relationship requests use verified identity and route-bound
// proofs. The command checks current authorization and the edge under lock.
func (s *Server) issueRelationship(w http.ResponseWriter, r *http.Request, issueID, edgeID string, confirmation bool) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	method := http.MethodPost
	switch {
	case confirmation:
		method = http.MethodGet
	case edgeID != "":
		method = http.MethodDelete
	}
	if r.Method != method {
		methodNotAllowed(w, method)
		return
	}
	handler := s.issueRelationships
	if handler == nil || !issues.ValidID(issueID) || (edgeID != "" && !issues.ValidID(edgeID)) {
		writeRelationshipError(w, issues.ErrIssueUnavailable)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeRelationshipError(w, issues.ErrInvalidRelationship)
		return
	}
	path := issueRelationshipPath(issueID)
	if edgeID != "" {
		path += "/" + edgeID
	}
	if confirmation {
		handler.confirmRemoval(w, r, actor, session, path, issueID, edgeID)
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	proofs := r.Header.Values(relationshipProofHeader)
	if len(proofs) != 1 {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	var err error
	if edgeID == "" {
		if !equalSignature(proofs[0], handler.sign(actor, session, "put", path, "")) {
			writeIssueError(w, http.StatusForbidden, "invalid_form_token")
			return
		}
		sibling, kind, status := readRelationshipDraft(w, r)
		if status != 0 {
			writeIssueError(w, status, "invalid_relationship")
			return
		}
		if sibling == issueID {
			writeRelationshipError(w, issues.ErrIssueUnavailable)
			return
		}
		err = handler.writer.PutIssueRelationship(r.Context(), actor, issueID, sibling, kind)
	} else {
		if r.ContentLength != 0 {
			writeRelationshipError(w, issues.ErrInvalidRelationship)
			return
		}
		version, ok := handler.verifyRemovalProof(actor, session, path, proofs[0])
		if !ok {
			writeIssueError(w, http.StatusForbidden, "invalid_form_token")
			return
		}
		err = handler.writer.RemoveIssueRelationship(r.Context(), actor, issueID, edgeID, version)
	}
	if err != nil {
		writeRelationshipError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *issueRelationshipHandler) confirmRemoval(w http.ResponseWriter, r *http.Request, actor, session, path, issueID, edgeID string) {
	edge, err := h.writer.ReadIssueRelationshipRemoval(r.Context(), actor, issueID, edgeID)
	if err != nil {
		writeRelationshipError(w, err)
		return
	}
	label := relationshipKindLabel(edge.Kind)
	if edge.ReadOnly || edge.ID != edgeID || !issues.ValidID(edge.SiblingID) || edge.SiblingID == issueID || edge.Version < 1 || label == "" {
		writeRelationshipError(w, issues.ErrIssueUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		SiblingSummary string `json:"sibling_summary"`
		Kind           string `json:"kind"`
		Proof          string `json:"proof"`
	}{edge.SiblingSummary, label, h.removalProof(actor, session, path, edge.Version)})
}

func readRelationshipDraft(w http.ResponseWriter, r *http.Request) (sibling string, kind, status int) {
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return "", 0, http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return "", 0, http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelationshipRequestBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return "", 0, http.StatusRequestEntityTooLarge
	}
	if err != nil || !utf8.Valid(body) {
		return "", 0, http.StatusBadRequest
	}
	return decodeRelationshipDraft(body)
}

func decodeRelationshipDraft(body []byte) (sibling string, kind, status int) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return "", 0, http.StatusBadRequest
	}
	kind = issues.RelationshipRelated
	seen := make(map[string]bool, 2)
	for decoder.More() {
		member, err := decoder.Token()
		field, isString := member.(string)
		if err != nil || !isString || seen[field] {
			return "", 0, http.StatusBadRequest
		}
		seen[field] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return "", 0, http.StatusBadRequest
		}
		switch field {
		case "sibling_id":
			if !validIssuePatchString(value) || json.Unmarshal(value, &sibling) != nil || !issues.ValidID(sibling) {
				return "", 0, http.StatusBadRequest
			}
		case "kind":
			parsed, err := strconv.Atoi(string(value))
			if err != nil || (parsed != issues.RelationshipRelated && parsed != issues.RelationshipParentOf && parsed != issues.RelationshipChildOf) {
				return "", 0, http.StatusBadRequest
			}
			kind = parsed
		default:
			return "", 0, http.StatusBadRequest
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || sibling == "" {
		return "", 0, http.StatusBadRequest
	}
	if _, err := decoder.Token(); err != io.EOF {
		return "", 0, http.StatusBadRequest
	}
	return sibling, kind, 0
}

func writeRelationshipError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "relationship_unavailable")
	case errors.Is(err, issues.ErrRelationshipForbidden):
		writeIssueError(w, http.StatusForbidden, "relationship_forbidden")
	case errors.Is(err, issues.ErrRelationshipStale):
		writeIssueError(w, http.StatusConflict, "relationship_confirmation_stale")
	case errors.Is(err, issues.ErrInvalidRelationship):
		writeIssueError(w, http.StatusBadRequest, "invalid_relationship")
	default:
		writeIssueError(w, http.StatusInternalServerError, "relationship_failed")
	}
}

type relationshipInspectorView struct {
	Rows                  []relationshipInspectorRow
	WritePath, WriteProof string
}

type relationshipInspectorRow struct {
	Kind, SiblingSummary, SiblingURL, RemovalURL string
}

func (s *Server) relationshipInspector(actor, session string, detail *issues.Details) *relationshipInspectorView {
	if detail == nil || !issues.ValidID(detail.ID) {
		return nil
	}
	view := &relationshipInspectorView{}
	if s.issueRelationships != nil && detail.CanManageRelationships {
		view.WritePath = issueRelationshipPath(detail.ID)
		view.WriteProof = s.issueRelationships.sign(actor, session, "put", view.WritePath, "")
	}
	for _, edge := range detail.Relationships {
		label := relationshipKindLabel(edge.Kind)
		if !issues.ValidID(edge.SiblingID) || edge.SiblingID == detail.ID || label == "" {
			continue
		}
		row := relationshipInspectorRow{Kind: label, SiblingSummary: edge.SiblingSummary,
			SiblingURL: workspacePath + "?issue=" + edge.SiblingID + "#issue-inspector"}
		if view.WritePath != "" && !edge.ReadOnly && edge.Version > 0 && issues.ValidID(edge.ID) {
			row.RemovalURL = view.WritePath + "/" + edge.ID
		}
		view.Rows = append(view.Rows, row)
	}
	if len(view.Rows) == 0 && view.WritePath == "" {
		return nil
	}
	return view
}

const issueRelationshipScript = `<script>
(() => {
  const section = document.querySelector("[data-issue-relationships]");
  const form = section?.querySelector("[data-relationship-add]");
  if (!form) return;
  const message = section.querySelector("[data-relationship-error]");
  const submit = form.querySelector("button[type=submit]");
  const dialog = section.querySelector("dialog");
  const detail = dialog.querySelector("[data-relationship-confirm-detail]");
  const confirmError = dialog.querySelector("[data-relationship-confirm-error]");
  const remove = dialog.querySelector("[data-relationship-confirm]");
  const cancel = dialog.querySelector("[data-relationship-cancel]");
  let removal;
  let busy = false;

  submit.disabled = false;
  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (busy) return;
    busy = true;
    submit.disabled = true;
    message.textContent = "";
    try {
      const response = await fetch(form.action, {
        method: "POST",
        headers: {"Content-Type": "application/json", "X-Issue-Relationship-Proof": form.dataset.proof},
        body: JSON.stringify({sibling_id: form.elements.sibling_id.value.trim(), kind: Number(form.elements.kind.value)}),
      });
      if (response.status === 204) window.location.reload();
      else message.textContent = "The relationship could not be saved.";
    } catch {
      message.textContent = "The outcome could not be confirmed. Reload the issue to check its relationships.";
    } finally {
      submit.disabled = false;
      busy = false;
    }
  });

  for (const trigger of section.querySelectorAll("[data-relationship-remove]")) {
    trigger.disabled = false;
    trigger.addEventListener("click", async () => {
      if (busy || dialog.open) return;
      busy = true;
      trigger.disabled = true;
      message.textContent = "";
      try {
        const path = trigger.dataset.relationshipRemove;
        const response = await fetch(path + "/confirmation");
        if (!response.ok) throw new Error("Unavailable relationship");
        const confirmation = await response.json();
        detail.textContent = confirmation.kind + " " + confirmation.sibling_summary;
        confirmError.textContent = "";
        remove.disabled = false;
        removal = {path, proof: confirmation.proof, trigger};
        dialog.showModal();
      } catch {
        message.textContent = "The relationship is unavailable. Reload the issue to see its current relationships.";
      } finally {
        trigger.disabled = false;
        busy = false;
      }
    });
  }
  dialog.addEventListener("cancel", event => {
    if (busy) event.preventDefault();
  });
  dialog.addEventListener("close", () => {
    removal?.trigger.focus();
    removal = undefined;
  });
  cancel.addEventListener("click", () => dialog.close());
  remove.addEventListener("click", async () => {
    if (busy || !removal) return;
    busy = true;
    cancel.disabled = true;
    remove.disabled = true;
    confirmError.textContent = "";
    try {
      const response = await fetch(removal.path, {method: "DELETE", headers: {"X-Issue-Relationship-Proof": removal.proof}});
      if (response.status === 204) window.location.reload();
      else {
        confirmError.textContent = "This relationship could not be removed. Close this confirmation and reload the issue.";
        cancel.focus();
      }
    } catch {
      confirmError.textContent = "The outcome could not be confirmed. Reload the issue to see its current relationships.";
      cancel.focus();
    } finally {
      cancel.disabled = false;
      busy = false;
    }
  });
})();
</script>`
