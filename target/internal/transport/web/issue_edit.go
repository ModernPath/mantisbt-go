package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
)

// Leave room for escaped JSON across the bounded issue fields.
const maxIssuePatchBytes = 320 << 10

type issueEditHandler struct {
	service issues.IssueEditor
	secret  [32]byte
}

type issueHandlerLister interface {
	ListIssueHandlers(ctx context.Context, actor, issueID, query, after string) (issues.IssueHandlerPage, error)
}

func (s *Server) AttachIssueEditing(service issues.IssueEditor) error {
	handler := &issueEditHandler{service: service}
	if _, err := rand.Read(handler.secret[:]); err != nil {
		return err
	}
	s.issueEdit = handler
	return nil
}

func (h *issueEditHandler) sign(actor, session, issueID string, revision int64) string {
	scope, _ := json.Marshal([5]string{"workspace.issue.edit", actor, session, issueID, strconv.FormatInt(revision, 10)})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Epic 942 W1 and W2 keep the scoped issue route, even when a caller sends no valid edit.
func (s *Server) patchIssue(w http.ResponseWriter, r *http.Request, issueID, actor, session string) {
	if !issues.ValidID(issueID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		writeIssueError(w, http.StatusForbidden, "invalid_origin")
		return
	}
	if s.issueEdit == nil {
		methodNotAllowed(w, "GET")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_patch")
		return
	}
	draft, proof, status := readIssuePatch(w, r, issueID)
	if status != 0 {
		writeIssueError(w, status, "invalid_issue_patch")
		return
	}
	if !equalSignature(proof, s.issueEdit.sign(actor, session, issueID, draft.Revision)) {
		writeIssueError(w, http.StatusForbidden, "invalid_form_token")
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if err := draft.Validate(); err != nil {
		writeIssueEditError(w, err)
		return
	}
	state, err := s.issueEdit.service.EditIssue(r.Context(), actor, draft)
	if err != nil || !issues.ValidID(state.ProjectID) || state.Revision < 1 {
		writeIssueEditError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Revision int64  `json:"revision"`
		Location string `json:"location"`
	}{state.Revision, queueURL(reporting.Request{Project: state.ProjectID}, 0, issueID) + "#issue-inspector"})
}

func readIssuePatch(w http.ResponseWriter, r *http.Request, issueID string) (issues.IssueEditDraft, string, int) {
	var draft issues.IssueEditDraft
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "application/json" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		return draft, "", http.StatusUnsupportedMediaType
	}
	if r.Body == nil {
		return draft, "", http.StatusBadRequest
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxIssuePatchBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return draft, "", http.StatusRequestEntityTooLarge
	}
	if err != nil || !utf8.Valid(body) {
		return draft, "", http.StatusBadRequest
	}
	draft, proof, err := decodeIssuePatch(body, issueID)
	if err != nil {
		return draft, "", http.StatusBadRequest
	}
	return draft, proof, 0
}

func decodeIssuePatch(body []byte, issueID string) (issues.IssueEditDraft, string, error) {
	invalid := issues.ErrInvalidIssueEdit
	decoder := json.NewDecoder(bytes.NewReader(body))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return issues.IssueEditDraft{}, "", invalid
	}
	draft := issues.IssueEditDraft{IssueID: issueID}
	var proof string
	seen := make(map[string]bool, 8)
	for decoder.More() {
		member, err := decoder.Token()
		field, isString := member.(string)
		if err != nil || !isString || seen[field] {
			return issues.IssueEditDraft{}, "", invalid
		}
		seen[field] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return issues.IssueEditDraft{}, "", invalid
		}
		switch field {
		case "revision", "priority":
			number, err := strconv.ParseInt(string(value), 10, 64)
			if err != nil || strconv.FormatInt(number, 10) != string(value) || (field == "revision" && number < 1) {
				return issues.IssueEditDraft{}, "", invalid
			}
			if field == "revision" {
				draft.Revision = number
			} else {
				priority := int(number)
				if int64(priority) != number {
					return issues.IssueEditDraft{}, "", invalid
				}
				draft.Priority = &priority
			}
		case "form_token", "summary", "description", "steps_to_reproduce", "additional_information", "assignee":
			var text string
			if field != "assignee" || string(value) != "null" {
				if !validIssuePatchString(value) || json.Unmarshal(value, &text) != nil {
					return issues.IssueEditDraft{}, "", invalid
				}
			}
			switch field {
			case "form_token":
				proof = text
			case "summary":
				draft.Summary = &text
			case "description":
				draft.Description = &text
			case "steps_to_reproduce":
				draft.Steps = &text
			case "additional_information":
				draft.Additional = &text
			case "assignee":
				draft.Assignee = &text
			}
		default:
			return issues.IssueEditDraft{}, "", invalid
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || !seen["revision"] || !seen["form_token"] {
		return issues.IssueEditDraft{}, "", invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return issues.IssueEditDraft{}, "", invalid
	}
	return draft, proof, nil
}

// The decoder accepts orphaned UTF-16 escapes by replacing them. Refuse them
// before unmarshalling a JSON string so a submitted edit cannot change meaning.
func validIssuePatchString(value []byte) bool {
	if len(value) < 2 || value[0] != '"' || value[len(value)-1] != '"' {
		return false
	}
	for i := 1; i < len(value)-1; i++ {
		if value[i] != '\\' {
			continue
		}
		i++
		if i >= len(value)-1 {
			return false
		}
		if value[i] != 'u' {
			continue
		}
		if i+4 >= len(value)-1 {
			return false
		}
		unit, err := strconv.ParseUint(string(value[i+1:i+5]), 16, 16)
		i += 4
		if err != nil || (unit >= 0xDC00 && unit <= 0xDFFF) {
			return false
		}
		if unit < 0xD800 || unit > 0xDBFF {
			continue
		}
		if i+6 >= len(value) || value[i+1] != '\\' || value[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(value[i+3:i+7]), 16, 16)
		if err != nil || low < 0xDC00 || low > 0xDFFF {
			return false
		}
		i += 6
	}
	return true
}

func writeIssueEditError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, issues.ErrIssueUnavailable):
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
	case errors.Is(err, issues.ErrIssueEditForbidden):
		writeIssueError(w, http.StatusForbidden, "issue_edit_forbidden")
	case errors.Is(err, issues.ErrIssueEditStale):
		writeIssueError(w, http.StatusConflict, "issue_edit_stale")
	case errors.Is(err, issues.ErrInvalidIssueEdit):
		writeIssueError(w, http.StatusUnprocessableEntity, "invalid_issue_edit")
	case errors.Is(err, issues.ErrIssueHandlerUnavailable):
		writeIssueError(w, http.StatusUnprocessableEntity, "issue_handler_unavailable")
	default:
		writeIssueError(w, http.StatusInternalServerError, "issue_edit_failed")
	}
}

func issueHandlerSegment(rawTarget string) (string, bool) {
	path, _, _ := strings.Cut(rawTarget, "?")
	parent, present := strings.CutSuffix(path, "/handlers")
	issueID, inside := issueDetailSegment(parent)
	return issueID, present && inside
}

// Epic 942 A1/A2 use the current authorized candidate list, independent of edit permission.
func (s *Server) issueHandlers(w http.ResponseWriter, r *http.Request, issueID string) {
	session := requestSession(r)
	actor, ok := s.sessions.Actor(session)
	if !ok {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if s.issueEdit == nil || !issues.ValidID(issueID) {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	lister, available := s.issueEdit.service.(issueHandlerLister)
	if !available {
		writeIssueError(w, http.StatusNotFound, "issue_unavailable")
		return
	}
	query, after, valid := issueHandlerQuery(r.URL.RawQuery)
	if !valid {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_handler_query")
		return
	}
	page, err := lister.ListIssueHandlers(r.Context(), actor, issueID, query, after)
	if errors.Is(err, issues.ErrInvalidIssueEdit) {
		writeIssueError(w, http.StatusBadRequest, "invalid_issue_handler_query")
		return
	}
	if err != nil {
		writeIssueEditError(w, err)
		return
	}
	if current, active := s.sessions.Actor(session); !active || current != actor {
		writeIssueError(w, http.StatusUnauthorized, "session_required")
		return
	}
	if page.Candidates == nil {
		page.Candidates = []issues.IssueHandler{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func issueHandlerQuery(raw string) (query, after string, valid bool) {
	if len(raw) > maxFormBytes {
		return "", "", false
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return "", "", false
	}
	for key, list := range values {
		if (key != "q" && key != "after") || len(list) != 1 || !utf8.ValidString(list[0]) || strings.ContainsRune(list[0], 0) {
			return "", "", false
		}
	}
	return values.Get("q"), values.Get("after"), true
}

type issueEditView struct {
	*issues.IssueEditControls
	Token string
}

const issueEditScript = `{{if .IssueEdit}}<script>
for (const form of document.querySelectorAll('form[data-issue-write]')) {
    const save = form.querySelector('button[type="submit"]');
    const error = form.querySelector('[role="alert"]');
    const reload = form.querySelector('[data-reload-issue]');
    reload.addEventListener('click', event => {
        event.preventDefault();
        window.location.reload();
    });
    const inputs = Array.from(form.querySelectorAll('[data-issue-field]'));
    const original = new Map(inputs.map(input => [input, input.value]));
    save.disabled = false;
    form.addEventListener('submit', async event => {
        event.preventDefault();
        if (save.disabled) return;
        error.textContent = '';
        reload.hidden = true;
        for (const input of inputs) input.removeAttribute('aria-invalid');
        const changed = inputs.filter(input => input.value !== original.get(input));
        if (changed.length === 0) {
            error.textContent = 'There are no changes to save.';
            return;
        }
        const revision = form.dataset.revision;
        const draft = {form_token: form.dataset.token};
        for (const input of changed) {
            draft[input.name] = input.name === 'priority' ? input.valueAsNumber :
                input.name === 'assignee' && input.value === '' ? null : input.value;
        }
        save.disabled = true;
        try {
            // Keep the exact int64 rendered by the server, including numbers beyond JS integer precision.
            const body = '{"revision":' + revision + ',' + JSON.stringify(draft).slice(1);
            const response = await fetch(form.action, {
                method: 'PATCH', credentials: 'same-origin', headers: {'Content-Type': 'application/json'}, body
            });
            if (response.ok) {
                window.location.reload();
                return;
            }
            const result = await response.json();
            if (response.status === 409) {
                error.textContent = 'This issue changed while you were editing. Reload the issue before saving.';
                reload.hidden = false;
                return;
            }
            const messages = {
                invalid_issue_edit: 'Check the changed fields and try again.',
                issue_handler_unavailable: 'Choose an eligible handler.',
                issue_edit_forbidden: 'You no longer have permission to make this change.',
                issue_unavailable: 'This issue is no longer available.',
                invalid_form_token: 'Reload the issue to open a new form.',
                session_required: 'Sign in again before saving this issue.'
            };
            error.textContent = messages[result.error] || 'The issue could not be saved.';
            if (result.error === 'invalid_form_token') reload.hidden = false;
            if (response.status === 422) {
                for (const input of changed) input.setAttribute('aria-invalid', 'true');
                changed[0].focus();
            }
        } catch {
            error.textContent = 'The issue could not be saved.';
        } finally {
            save.disabled = false;
        }
    });
}
const picker = document.querySelector('[data-issue-handler-picker]');
if (picker) {
    const select = document.getElementById('issue-assignee');
    const searchForm = picker.querySelector('form');
    const search = picker.querySelector('input');
    const searchButton = searchForm.querySelector('button');
    const more = picker.querySelector('[data-next-candidate]');
    const status = picker.querySelector('[role="status"]');
    let next = more.dataset.nextCandidate;
    let query = '';
    let pending = false;
    searchButton.disabled = false;
    more.disabled = false;
    async function listHandlers(newSearch) {
        if (pending) return;
        const requestedQuery = newSearch ? search.value : query;
        const params = new URLSearchParams({q: requestedQuery});
        if (!newSearch && next) params.set('after', next);
        pending = true;
        searchButton.disabled = true;
        more.disabled = true;
        try {
            const response = await fetch(picker.dataset.issueHandlerPicker + '?' + params, {credentials: 'same-origin'});
            if (!response.ok) throw new Error('Candidate search refused');
            const page = await response.json();
            if (newSearch) {
                for (const option of Array.from(select.options)) {
                    if (!option.hasAttribute('data-permanent') && !option.selected) option.remove();
                }
            }
            const known = new Set(Array.from(select.options, option => option.value));
            for (const handler of page.candidates) {
                if (!known.has(handler.id)) {
                    select.add(new Option(handler.name + ' (' + handler.id + ')', handler.id));
                    known.add(handler.id);
                }
            }
            query = requestedQuery;
            next = page.next;
            more.hidden = !next;
            status.textContent = page.candidates.length === 0 ? 'No matching handlers.' :
                page.candidates.length + ' matching handlers loaded.';
        } catch {
            status.textContent = 'Handlers could not be loaded.';
        } finally {
            pending = false;
            searchButton.disabled = false;
            more.disabled = false;
        }
    }
    searchForm.addEventListener('submit', event => {
        event.preventDefault();
        listHandlers(true);
    });
    more.addEventListener('click', () => listHandlers(false));
}
</script>{{end}}`
