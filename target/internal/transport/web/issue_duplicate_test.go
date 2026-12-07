package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

func TestIssueDuplicateHTTPSRecognizesProtectedRoute(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	send := issueLifecycleHTTPS(t, server)
	path := issueDetailPath + workspaceFixtureID(801) + "/duplicate"
	code, _, body := send(http.MethodPost, path, "", "", http.Header{})
	if code != http.StatusUnauthorized || body != "{\"error\":\"session_required\"}\n" {
		t.Fatalf("signed-out duplicate route returned %d %q", code, body)
	}
	code, _, body = send(http.MethodPost, path, session, "", http.Header{})
	if code != http.StatusNotFound || body != "{\"error\":\"issue_unavailable\"}\n" {
		t.Fatalf("unconfigured duplicate route returned %d %q", code, body)
	}
}

type duplicateWriterCall struct {
	actor string
	draft issues.IssueDuplicateDraft
}

type duplicateRecordingWriter struct {
	calls    chan duplicateWriterCall
	refusals map[string]error
	result   issues.IssueLifecycleWriteResult
}

func (w *duplicateRecordingWriter) ResolveDuplicate(_ context.Context, actor string, draft issues.IssueDuplicateDraft) (issues.IssueLifecycleWriteResult, error) {
	w.calls <- duplicateWriterCall{actor: actor, draft: draft}
	return w.result, w.refusals[draft.OriginalID]
}

func TestIssueDuplicateHTTPSRequiresAuthorizedRequestAndScopedProof(t *testing.T) {
	server, session, otherSession := verifyProjectSessions(t)
	source, original := workspaceFixtureID(801), workspaceFixtureID(802)
	refusals := []struct {
		name   string
		id     string
		err    error
		status int
		code   string
	}{
		{"hidden original", workspaceFixtureID(804), issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{"missing original", workspaceFixtureID(805), issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{"pair held", workspaceFixtureID(806), issues.ErrRelationshipForbidden, 403, "issue_lifecycle_forbidden"},
		{"resolve denied", workspaceFixtureID(807), issues.ErrLifecycleForbidden, 403, "issue_lifecycle_forbidden"},
		{"stale revision", workspaceFixtureID(808), issues.ErrIssueLifecycleStale, 409, "issue_revision_stale"},
		{"unverified linked fields", workspaceFixtureID(809), issues.ErrLifecycleFields, 422, "lifecycle_fields_unavailable"},
		{"dependency blocked", workspaceFixtureID(810), issues.ErrLifecycleDependencies, 422, "lifecycle_dependencies_blocked"},
		{"unavailable policy", workspaceFixtureID(811), issues.ErrLifecycleUnavailable, 503, "lifecycle_unavailable"},
		{"unexpected private error", workspaceFixtureID(812), errors.New("private original diagnostic"), 500, "issue_lifecycle_failed"},
	}
	writer := &duplicateRecordingWriter{calls: make(chan duplicateWriterCall, 20), refusals: make(map[string]error),
		result: issues.IssueLifecycleWriteResult{
			ProjectID: pilotProject, Revision: 5, Transition: issues.LifecycleResult{Status: 80, Resolution: 60},
		},
	}
	for _, refusal := range refusals {
		writer.refusals[refusal.id] = refusal.err
	}
	if err := server.AttachIssueDuplicate(writer); err != nil {
		t.Fatal(err)
	}
	if err := server.AttachIssueLifecycle(&issueLifecycleRecordingWriter{}); err != nil {
		t.Fatal(err)
	}
	path := issueDuplicatePath(source)
	body := fmt.Sprintf(`{"revision":4,"original_id":%q}`, original)
	signature := server.issueDuplicate.proof(firstActor, session, source, 4)
	headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}, issueDuplicateProofHeader: {signature}}
	send := issueLifecycleHTTPS(t, server)
	assert := func(t *testing.T, method, target, requestSession, payload string, status int, errorCode string, modify func(http.Header)) {
		t.Helper()
		requestHeaders := headers.Clone()
		if modify != nil {
			modify(requestHeaders)
		}
		actual, responseHeaders, response := send(method, target, requestSession, payload, requestHeaders)
		if actual != status || responseHeaders.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d %q, want %d %q", method, target, actual, response, status, errorCode)
		}
		if errorCode != "" && response != fmt.Sprintf("{\"error\":%q}\n", errorCode) {
			t.Fatalf("%s %s error = %q, want %q without diagnostics", method, target, response, errorCode)
		}
	}
	assert(t, http.MethodGet, path, session, "", 405, "", nil)
	assert(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Del("Origin") })
	assert(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Set("Origin", "https://different-origin.invalid") })
	assert(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Add("Origin", testOrigin) })
	assert(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Del(issueDuplicateProofHeader) })
	assert(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Add(issueDuplicateProofHeader, signature) })
	assert(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) {
		h.Set(issueDuplicateProofHeader, server.issueLifecycle.proof(firstActor, session, source, 4))
	})
	assert(t, http.MethodPost, path, otherSession, body, 403, "invalid_form_token", nil)
	assert(t, http.MethodPost, issueDuplicatePath(workspaceFixtureID(803)), session, body, 403, "invalid_form_token", nil)
	assert(t, http.MethodPost, issueDuplicatePath("malformed"), session, body, 404, "issue_unavailable", nil)
	assert(t, http.MethodPost, path, session, strings.Replace(body, `"revision":4`, `"revision":5`, 1), 403, "invalid_form_token", nil)
	sameActorSession, ok, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !ok || sameActorSession == session {
		t.Fatalf("could not create another session: %v", err)
	}
	assert(t, http.MethodPost, path, sameActorSession, body, 403, "invalid_form_token", nil)
	revokedProof := server.issueDuplicate.proof(firstActor, sameActorSession, source, 4)
	server.sessions.End(sameActorSession)
	assert(t, http.MethodPost, path, sameActorSession, body, 401, "session_required", func(h http.Header) {
		h.Set(issueDuplicateProofHeader, revokedProof)
	})
	assert(t, http.MethodPost, path+"?", session, body, 400, "invalid_issue_duplicate", nil)
	assert(t, http.MethodPost, path, session, body, 415, "invalid_issue_duplicate", func(h http.Header) { h.Set("Content-Type", "text/plain") })
	assert(t, http.MethodPost, path, session, strings.Repeat(" ", maxIssueDuplicateBytes+1), 413, "invalid_issue_duplicate", nil)
	assert(t, http.MethodPost, path, session, fmt.Sprintf(`{"revision":4,"original_id":%q}`, source), 422, "invalid_lifecycle_action", nil)
	if len(writer.calls) != 0 {
		t.Fatal("refused request reached the duplicate writer")
	}
	for _, refusal := range refusals {
		t.Run(refusal.name, func(t *testing.T) {
			assert(t, http.MethodPost, path, session, fmt.Sprintf(`{"revision":4,"original_id":%q}`, refusal.id), refusal.status, refusal.code, nil)
			select {
			case call := <-writer.calls:
				if call.actor != firstActor || call.draft.IssueID != source || call.draft.Revision != 4 || call.draft.OriginalID != refusal.id {
					t.Fatalf("unexpected duplicate dispatch: %+v", call)
				}
			default:
				t.Fatal("authorized request did not reach command")
			}
		})
	}
	code, _, response := send(http.MethodPost, path, session, body, headers)
	location := "/workspace?issue=" + source + "&project=" + pilotProject + "#issue-inspector"
	locationJSON, err := json.Marshal(location)
	if err != nil {
		t.Fatal(err)
	}
	expected := fmt.Sprintf("{\"project_id\":%q,\"revision\":5,\"status\":80,\"resolution\":60,\"location\":%s}\n",
		pilotProject, locationJSON)
	if code != http.StatusOK || response != expected || strings.Contains(response, original) {
		t.Fatalf("authorized result = %d %q", code, response)
	}
	select {
	case call := <-writer.calls:
		if call.actor != firstActor || call.draft != (issues.IssueDuplicateDraft{IssueID: source, OriginalID: original, Revision: 4}) {
			t.Fatalf("unexpected duplicate dispatch: %+v", call)
		}
	default:
		t.Fatal("valid request did not reach command")
	}
}

func TestIssueDuplicateStrictJSON(t *testing.T) {
	source, original := workspaceFixtureID(801), workspaceFixtureID(802)
	for _, body := range []string{
		`null`, `[]`, `{}`, `{"revision":1}`, `{"original_id":"` + original + `"}`,
		`{"revision":1,"rev\u0069sion":1,"original_id":"` + original + `"}`,
		`{"revision":1,"original_id":"` + original + `","original_\u0069d":"` + original + `"}`,
		`{"Revision":1,"original_id":"` + original + `"}`,
		`{"revision":1,"original_id":"` + original + `","issue_id":"` + source + `"}`,
		`{"revision":1,"original_id":"` + original + `","status":80}`,
		`{"revision":1,"original_id":"` + original + `"}{}`,
		`{"revision":1,"original_id":null}`, `{"revision":1,"original_id":"unknown"}`,
		`{"revision":1,"original_id":"\ud800"}`,
		`{"revision":0,"original_id":"` + original + `"}`,
		`{"revision":1.0,"original_id":"` + original + `"}`,
		`{"revision":9223372036854775808,"original_id":"` + original + `"}`,
	} {
		if _, ok := decodeIssueDuplicate([]byte(body), source); ok {
			t.Errorf("unexpectedly accepted %q", body)
		}
	}
	body := fmt.Sprintf(`{"original_id":%q,"revision":1}`, original)
	if draft, ok := decodeIssueDuplicate([]byte(body), source); !ok || draft != (issues.IssueDuplicateDraft{IssueID: source, OriginalID: original, Revision: 1}) {
		t.Fatalf("valid bounded draft = %+v, accepted=%t", draft, ok)
	}
}
