package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type issueLifecycleWriterCall struct {
	actor string
	draft issues.IssueLifecycleDraft
}

type issueLifecycleRecordingWriter struct {
	calls  chan issueLifecycleWriterCall
	result issues.IssueLifecycleWriteResult
	err    error
}

func (w *issueLifecycleRecordingWriter) ChangeIssueLifecycle(_ context.Context, actor string, draft issues.IssueLifecycleDraft) (issues.IssueLifecycleWriteResult, error) {
	w.calls <- issueLifecycleWriterCall{actor: actor, draft: draft}
	return w.result, w.err
}

func issueLifecycleHTTPS(t *testing.T, server *Server) func(method, path, session, body string, headers http.Header) (int, http.Header, string) {
	t.Helper()
	listener := httptest.NewTLSServer(server)
	t.Cleanup(listener.Close)
	return func(method, path, session, body string, headers http.Header) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, listener.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = testAuthority
		req.Header = headers.Clone()
		if session != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		}
		response, err := listener.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		payload, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header, string(payload)
	}
}

// Epic 943 S1, TestCase 05809e25-2b96-4633-848d-f60122da7c49, exercises authenticated HTTPS admission.
func TestIssueLifecycleHTTPSAdmission(t *testing.T) {
	server, session, otherSession := verifyProjectSessions(t)
	issueID := workspaceFixtureID(801)
	path := issueDetailPath + issueID + "/status"
	actor, ok := server.sessions.Actor(session)
	if !ok {
		t.Fatal("fixture did not create an active session")
	}
	writer := &issueLifecycleRecordingWriter{calls: make(chan issueLifecycleWriterCall, 20), result: issues.IssueLifecycleWriteResult{
		ProjectID: workspaceFixtureID(802), Revision: 5, Transition: issues.LifecycleResult{Status: 20, Resolution: 10},
	}}
	if err := server.AttachIssueLifecycle(writer); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, server)
	proof := server.issueLifecycle.proof(actor, session, issueID, 4)
	headers := make(http.Header)
	headers.Set("Origin", testOrigin)
	headers.Set("Content-Type", "application/json")
	headers.Set(issueLifecycleProofHeader, proof)
	body := `{"action":"change_status","revision":4,"status":20}`
	code, responseHeaders, payload := send(http.MethodPatch, path, session, body, headers)
	if code != http.StatusOK || responseHeaders.Get("Cache-Control") != "no-store" || !strings.Contains(payload, `"revision":5`) {
		t.Fatalf("eligible HTTPS lifecycle mutation = %d, %v, %q", code, responseHeaders, payload)
	}
	call := <-writer.calls
	if call.actor != actor || call.draft.IssueID != issueID || call.draft.Revision != 4 || call.draft.Request.Action != issues.ChangeStatus ||
		call.draft.Request.Resolution != nil || call.draft.Request.Status == nil || *call.draft.Request.Status != 20 {
		t.Fatalf("authenticated dispatch = %+v", call)
	}
	assert := func(method, target, token, body string, status int, errorCode string, modify func(http.Header)) {
		t.Helper()
		requestHeaders := headers.Clone()
		if modify != nil {
			modify(requestHeaders)
		}
		actual, _, payload := send(method, target, token, body, requestHeaders)
		if actual != status || (errorCode != "" && !strings.Contains(payload, `"`+errorCode+`"`)) {
			t.Fatalf("%s %s = %d %q, want %d %s", method, target, actual, payload, status, errorCode)
		}
	}
	assert(http.MethodPatch, path, "", body, 401, "session_required", nil)
	assert(http.MethodGet, path, session, body, 405, "", nil)
	assert(http.MethodPatch, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Set("Origin", "https://different.test") })
	assert(http.MethodPatch, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Add("Origin", testOrigin) })
	assert(http.MethodPatch, path+"?", session, body, 400, "invalid_issue_lifecycle", nil)
	assert(http.MethodPatch, path, session, body, 415, "invalid_issue_lifecycle", func(h http.Header) { h.Set("Content-Type", "text/plain") })
	assert(http.MethodPatch, path, session, strings.Repeat(" ", maxIssueLifecycleBytes+1), 413, "invalid_issue_lifecycle", nil)
	assert(http.MethodPatch, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Del(issueLifecycleProofHeader) })
	assert(http.MethodPatch, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Add(issueLifecycleProofHeader, proof) })
	assert(http.MethodPatch, path, otherSession, body, 403, "invalid_form_token", nil)
	sameActorSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted || sameActorSession == session {
		t.Fatalf("fixture could not create another session: %t, %v", accepted, err)
	}
	assert(http.MethodPatch, path, sameActorSession, body, 403, "invalid_form_token", nil)
	revokedProof := server.issueLifecycle.proof(actor, sameActorSession, issueID, 4)
	server.sessions.End(sameActorSession)
	assert(http.MethodPatch, path, sameActorSession, body, 401, "session_required", func(h http.Header) {
		h.Set(issueLifecycleProofHeader, revokedProof)
	})
	assert(http.MethodPatch, issueDetailPath+workspaceFixtureID(803)+"/status", session, body, 403, "invalid_form_token", nil)
	assert(http.MethodPatch, path, session, strings.Replace(body, `"revision":4`, `"revision":5`, 1), 403, "invalid_form_token", nil)
	if len(writer.calls) != 0 {
		t.Fatal("a refused request reached the lifecycle writer")
	}
}

// Epic 943 S1 parses the action, revision, optional numeric values and an opaque handler.
func TestIssueLifecycleStrictJSON(t *testing.T) {
	issueID := workspaceFixtureID(801)
	for _, body := range []string{
		`null`, `[]`, `{}`, `{"action":"reopen"}`, `{"revision":1}`,
		`{"action":"reopen","revision":1,"actor":"override"}`,
		`{"action":"resolve","revision":1,"status":80,"resolution":20,"handler":null}`,
		`{"action":"resolve","revision":1,"status":80,"resolution":20,"handler":"a","han\u0064ler":"b"}`,
		`{"action":"resolve","revision":1,"status":80,"resolution":20,"fields":{"unknown":"value"}}`,
		`{"action":"reopen","Revision":1}`, `{"action":"reopen","revision":1,"revision":1}`,
		`{"action":"reopen","revision":1,"rev\u0069sion":1}`,
		`{"action":"reopen","action":"change_status","revision":1}`,
		`{"action":"reopen","revision":1,"status":null}`, `{"action":"reopen","revision":"1"}`,
		`{"action":"reopen","revision":1e0}`, `{"action":"reopen","revision":0}`,
		`{"action":"reopen","revision":9223372036854775808}`,
		`{"action":"reopen","revision":1,"resolution":-1}`,
		`{"action":"reopen","revision":1,"status":2147483648}`,
		`{"action":"reopen","revision":1} {}`, `{"action":"reopen","revision":1}x`,
	} {
		if _, err := decodeIssueLifecycle([]byte(body), issueID); !errors.Is(err, issues.ErrInvalidLifecycleAction) {
			t.Errorf("unexpectedly accepted %q: %v", body, err)
		}
	}
	draft, err := decodeIssueLifecycle([]byte(`{"action":"reopen","revision":1}`), issueID)
	if err != nil || draft.IssueID != issueID || draft.Revision != 1 || draft.Request.Action != issues.ReopenIssue ||
		draft.Request.Status != nil || draft.Request.Resolution != nil || draft.Request.Handler != nil {
		t.Fatalf("dedicated action preserves omitted fields: %+v, %v", draft, err)
	}
	draft, err = decodeIssueLifecycle([]byte(`{"action":"resolve","revision":1,"status":80,"resolution":20,"handler":"actor-123"}`), issueID)
	if err != nil || draft.Request.Handler == nil || *draft.Request.Handler != "actor-123" {
		t.Fatalf("explicit handler must bind as an opaque actor identifier: %+v, %v", draft, err)
	}
}

func TestIssueLifecycleScopedErrors(t *testing.T) {
	for _, scenario := range []struct {
		err    error
		status int
		code   string
	}{
		{issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{issues.ErrLifecycleForbidden, 403, "issue_lifecycle_forbidden"},
		{issues.ErrIssueLifecycleStale, 409, "issue_revision_stale"},
		{issues.ErrInvalidLifecycleAction, 422, "invalid_lifecycle_action"},
		{issues.ErrLifecycleFields, 422, "lifecycle_fields_unavailable"},
		{issues.ErrLifecycleHandler, 422, "lifecycle_handler_unavailable"},
		{issues.ErrLifecycleDependencies, 422, "lifecycle_dependencies_blocked"},
		{issues.ErrLifecycleUnavailable, 503, "lifecycle_unavailable"},
		{errors.New("fixture internal transaction error"), 500, "issue_lifecycle_failed"},
	} {
		response := httptest.NewRecorder()
		writeIssueLifecycleError(response, scenario.err)
		if response.Code != scenario.status || response.Body.String() != "{\"error\":\""+scenario.code+"\"}\n" {
			t.Errorf("%v mapped to %d %q", scenario.err, response.Code, response.Body.String())
		}
	}
}
