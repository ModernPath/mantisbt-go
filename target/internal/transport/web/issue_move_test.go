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

func TestIssueMoveHTTPSRecognizesProtectedRoute(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	send := issueLifecycleHTTPS(t, server)
	path := issueDetailPath + workspaceFixtureID(801) + "/moves"
	code, _, body := send(http.MethodPost, path, "", "", http.Header{})
	if code != http.StatusUnauthorized || body != "{\"error\":\"session_required\"}\n" {
		t.Fatalf("signed-out move route returned %d %q", code, body)
	}
	code, _, body = send(http.MethodPost, path, session, "", http.Header{})
	if code != http.StatusNotFound || body != "{\"error\":\"issue_unavailable\"}\n" {
		t.Fatalf("unconfigured move route returned %d %q", code, body)
	}
}

type moveWriterCall struct {
	actor string
	draft issues.IssueMoveDraft
}

type moveRecordingOutcome struct {
	result issues.IssueMoveResult
	err    error
}

type moveRecordingWriter struct {
	calls    chan moveWriterCall
	outcomes map[string]moveRecordingOutcome
}

func (w *moveRecordingWriter) MoveIssue(_ context.Context, actor string, draft issues.IssueMoveDraft) (issues.IssueMoveResult, error) {
	w.calls <- moveWriterCall{actor: actor, draft: draft}
	outcome, known := w.outcomes[draft.DestinationID]
	if !known {
		return issues.IssueMoveResult{}, errors.New("unexpected fixture destination")
	}
	return outcome.result, outcome.err
}

func TestIssueMoveHTTPSAdmissionAndScopedDestinationResponse(t *testing.T) {
	server, session, observer := verifyProjectSessions(t)
	source := workspaceFixtureID(801)
	partial := workspaceFixtureID(810)
	refusals := []struct {
		name        string
		destination string
		err         error
		status      int
		code        string
	}{
		{"same-project", pilotProject, issues.ErrInvalidIssueMove, 422, "invalid_issue_move"},
		{"disabled destination", disabledProject, issues.ErrIssueMoveForbidden, 403, "issue_move_forbidden"},
		{"hidden issue", workspaceFixtureID(804), issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{"missing issue", workspaceFixtureID(805), issues.ErrIssueUnavailable, 404, "issue_unavailable"},
		{"note permission", workspaceFixtureID(806), issues.ErrNoteForbidden, 403, "issue_move_forbidden"},
		{"read-only destination note", workspaceFixtureID(812), issues.ErrNoteReadOnly, 403, "issue_move_forbidden"},
		{"stale revision", workspaceFixtureID(807), issues.ErrIssueMoveStale, 409, "issue_revision_stale"},
		{"unverified mapping", workspaceFixtureID(808), issues.ErrIssueMoveMapping, 422, "issue_move_mapping_unavailable"},
		{"unavailable capability", workspaceFixtureID(809), issues.ErrIssueMoveUnavailable, 503, "issue_move_unavailable"},
		{"incomplete destination read", partial, nil, 500, "issue_move_failed"},
		{"unexpected private error", workspaceFixtureID(811), errors.New("protected move diagnostic"), 500, "issue_move_failed"},
	}
	writer := &moveRecordingWriter{calls: make(chan moveWriterCall, 20), outcomes: map[string]moveRecordingOutcome{
		publicProject: {result: issues.IssueMoveResult{IssueID: source, ProjectID: publicProject, Revision: 5}},
		otherPrivate:  {result: issues.IssueMoveResult{}},
	}}
	for _, refusal := range refusals {
		writer.outcomes[refusal.destination] = moveRecordingOutcome{err: refusal.err}
	}
	writer.outcomes[partial] = moveRecordingOutcome{result: issues.IssueMoveResult{IssueID: source, ProjectID: partial}}
	if err := server.AttachIssueMove(writer); err != nil {
		t.Fatal(err)
	}
	if err := server.AttachIssueDuplicate(&duplicateRecordingWriter{}); err != nil {
		t.Fatal(err)
	}
	path := issueMovePath(source)
	proof := server.issueMove.proof(firstActor, session, source, 4)
	headers := http.Header{"Origin": {testOrigin}, "Content-Type": {"application/json"}, issueMoveProofHeader: {proof}}
	// Note strings are serialized before reaching the request parser.
	payload := func(destination string) string {
		return fmt.Sprintf(`{"revision":4,"destination_project_id":%q}`, destination)
	}
	body := payload(publicProject)
	send := issueLifecycleHTTPS(t, server)
	expect := func(t *testing.T, method, target, requestSession, draft string, status int, errorCode string, modify func(http.Header)) {
		t.Helper()
		h := headers.Clone()
		if modify != nil {
			modify(h)
		}
		got, responseHeaders, response := send(method, target, requestSession, draft, h)
		if got != status || responseHeaders.Get("Cache-Control") != "no-store" || responseHeaders.Get("Location") != "" {
			t.Fatalf("%s %s returned %d %q, want %d %s without location", method, target, got, response, status, errorCode)
		}
		if errorCode != "" && response != fmt.Sprintf("{\"error\":%q}\n", errorCode) {
			t.Fatalf("issue move error %q, want %q without diagnostics", response, errorCode)
		}
	}
	expect(t, http.MethodGet, path, session, "", 405, "", nil)
	expect(t, http.MethodPost, issueMovePath("malformed"), session, body, 404, "issue_unavailable", nil)
	expect(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Del("Origin") })
	expect(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Set("Origin", "https://different-origin.invalid") })
	expect(t, http.MethodPost, path, session, body, 403, "invalid_origin", func(h http.Header) { h.Add("Origin", testOrigin) })
	expect(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Del(issueMoveProofHeader) })
	expect(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) { h.Add(issueMoveProofHeader, proof) })
	expect(t, http.MethodPost, path, session, body, 403, "invalid_form_token", func(h http.Header) {
		h.Set(issueMoveProofHeader, server.issueDuplicate.proof(firstActor, session, source, 4))
	})
	expect(t, http.MethodPost, path, observer, body, 403, "invalid_form_token", nil)
	expect(t, http.MethodPost, issueMovePath(workspaceFixtureID(802)), session, body, 403, "invalid_form_token", nil)
	expect(t, http.MethodPost, path, session, strings.Replace(body, `"revision":4`, `"revision":5`, 1), 403, "invalid_form_token", nil)
	replacementSession, ok, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !ok || replacementSession == session {
		t.Fatalf("could not create another session: %v", err)
	}
	expect(t, http.MethodPost, path, replacementSession, body, 403, "invalid_form_token", nil)
	revokedProof := server.issueMove.proof(firstActor, replacementSession, source, 4)
	server.sessions.End(replacementSession)
	expect(t, http.MethodPost, path, replacementSession, body, 401, "session_required", func(h http.Header) {
		h.Set(issueMoveProofHeader, revokedProof)
	})
	expect(t, http.MethodPost, path+"?", session, body, 400, "invalid_issue_move", nil)
	expect(t, http.MethodPost, path, session, body, 415, "invalid_issue_move", func(h http.Header) { h.Set("Content-Type", "text/plain") })
	expect(t, http.MethodPost, path, session, strings.Repeat(" ", maxIssueMoveBytes+1), 413, "invalid_issue_move", nil)
	for _, note := range []string{" \t ", strings.Repeat("e", 65536), "null\x00byte"} {
		data, err := json.Marshal(map[string]any{"revision": 4, "destination_project_id": publicProject, "note": note})
		if err != nil {
			t.Fatal(err)
		}
		expect(t, http.MethodPost, path, session, string(data), 422, "invalid_issue_move", nil)
	}
	if len(writer.calls) != 0 {
		t.Fatal("refused request reached the move writer")
	}
	expectCall := func(t *testing.T, destination string, note string) {
		t.Helper()
		select {
		case call := <-writer.calls:
			if call.actor != firstActor || call.draft.IssueID != source || call.draft.Revision != 4 ||
				call.draft.DestinationID != destination ||
				(note == "" && call.draft.Note != nil) || (note != "" && (call.draft.Note == nil || *call.draft.Note != note)) {
				t.Fatalf("unexpected move command: %+v", call)
			}
		default:
			t.Fatal("authorized request did not reach command")
		}
	}
	for _, refusal := range refusals {
		t.Run(refusal.name, func(t *testing.T) {
			expect(t, http.MethodPost, path, session, payload(refusal.destination), refusal.status, refusal.code, nil)
			expectCall(t, refusal.destination, "")
		})
	}

	moveWithNote, err := json.Marshal(map[string]any{"revision": 4, "destination_project_id": publicProject, "note": " keep the note \n"})
	if err != nil {
		t.Fatal(err)
	}
	code, _, response := send(http.MethodPost, path, session, string(moveWithNote), headers)
	location := "/workspace?issue=" + source + "&project=" + publicProject + "#issue-inspector"
	locationJSON, err := json.Marshal(location)
	if err != nil {
		t.Fatal(err)
	}
	if expected := fmt.Sprintf("{\"issue_id\":%q,\"project_id\":%q,\"revision\":5,\"location\":%s}\n",
		source, publicProject, locationJSON); code != http.StatusOK || response != expected {
		t.Fatalf("readable destination returned %d %q", code, response)
	}
	expectCall(t, publicProject, "keep the note")

	code, h, response := send(http.MethodPost, path, session, payload(otherPrivate), headers)
	if code != http.StatusNoContent || response != "" || h.Get("Content-Type") != "" ||
		h.Get("Location") != "" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("move with unreadable destination returned %d %q with headers %v", code, response, h)
	}
	expectCall(t, otherPrivate, "")
}

func TestIssueMoveStrictJSON(t *testing.T) {
	source, destination := workspaceFixtureID(801), publicProject
	for _, body := range []string{
		`null`, `[]`, `{}`, `{"revision":1}`, `{"destination_project_id":"` + destination + `"}`,
		`{"revision":1,"rev\u0069sion":1,"destination_project_id":"` + destination + `"}`,
		`{"revision":1,"destination_project_id":"` + destination + `","destination_pr\u006fject_id":"` + destination + `"}`,
		`{"Revision":1,"destination_project_id":"` + destination + `"}`,
		`{"revision":1,"destination_project_id":"` + destination + `","issue_id":"` + source + `"}`,
		`{"revision":1,"destination_project_id":"` + destination + `","note":"one","n\u006fte":"two"}`,
		`{"revision":1,"destination_project_id":"` + destination + `","note":null}`,
		`{"revision":1,"destination_project_id":"` + destination + `","note":"\ud800"}`,
		`{"revision":1,"destination_project_id":"` + destination + `"}{}`,
		`{"revision":1,"destination_project_id":null}`, `{"revision":1,"destination_project_id":"unknown"}`,
		`{"revision":0,"destination_project_id":"` + destination + `"}`,
		`{"revision":1.0,"destination_project_id":"` + destination + `"}`,
		`{"revision":9223372036854775808,"destination_project_id":"` + destination + `"}`,
	} {
		if _, ok := decodeIssueMove([]byte(body), source); ok {
			t.Errorf("unexpectedly accepted %q", body)
		}
	}
	body := fmt.Sprintf(`{"destination_project_id":%q,"revision":1}`, destination)
	if draft, ok := decodeIssueMove([]byte(body), source); !ok || draft != (issues.IssueMoveDraft{IssueID: source, DestinationID: destination, Revision: 1}) {
		t.Fatalf("valid bounded draft = %+v, accepted=%t", draft, ok)
	}
}
