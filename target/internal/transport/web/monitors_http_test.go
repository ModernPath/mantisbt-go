package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubMonitorStore struct {
	lastTarget string
	monitors   []issues.IssueMonitor
	listErr    error
}

func (s *stubMonitorStore) StartMonitoring(_ context.Context, _, targetActor, _ string) error {
	s.lastTarget = targetActor
	return nil
}
func (s *stubMonitorStore) StopMonitoring(_ context.Context, _, targetActor, _ string) error {
	s.lastTarget = targetActor
	return nil
}
func (s *stubMonitorStore) ListMonitors(context.Context, string, string) ([]issues.IssueMonitor, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	if s.monitors != nil {
		return s.monitors, nil
	}
	return []issues.IssueMonitor{}, nil
}

func TestWebMonitorsOriginAndPayload(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	store := &stubMonitorStore{}
	srv.AttachMonitors(store)

	req := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/bob", bytes.NewBufferString(`{bad`))
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req.Header.Set("Origin", testOrigin)
	rec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec, req) || rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON PUT status = %d, want 400", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodDelete, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/bob", nil)
	req2.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req2.Header.Set("Origin", testOrigin)
	rec2 := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec2, req2) || rec2.Code != http.StatusNoContent {
		t.Fatalf("DELETE monitor status = %d, want 204", rec2.Code)
	}

	// Chunked/unknown-length empty body on DELETE succeeds with 204.
	req2Chunked := httptest.NewRequest(http.MethodDelete, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/bob", bytes.NewBuffer(nil))
	req2Chunked.ContentLength = -1
	req2Chunked.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req2Chunked.Header.Set("Origin", testOrigin)
	rec2Chunked := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec2Chunked, req2Chunked) || rec2Chunked.Code != http.StatusNoContent {
		t.Fatalf("chunked empty DELETE monitor status = %d, want 204", rec2Chunked.Code)
	}

	// URL-escaped target path is unescaped before passing to MonitorStore.
	req3 := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/alice%40example.com", nil)
	req3.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req3.Header.Set("Origin", testOrigin)
	rec3 := httptest.NewRecorder()
	if !srv.handleMonitorRoute(rec3, req3) || rec3.Code != http.StatusNoContent {
		t.Fatalf("escaped target PUT status = %d, want 204", rec3.Code)
	}
	if store.lastTarget != "alice@example.com" {
		t.Fatalf("unescaped target = %q, want %q", store.lastTarget, "alice@example.com")
	}

	// Empty and '/' containing target paths are rejected with 400.
	for _, badTarget := range []string{"", "alice/bob", "alice%2Fbob"} {
		badReq := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/monitors/"+badTarget, nil)
		badReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		badReq.Header.Set("Origin", testOrigin)
		badRec := httptest.NewRecorder()
		if !srv.handleMonitorRoute(badRec, badReq) || badRec.Code != http.StatusBadRequest {
			t.Fatalf("bad target %q status = %d, want 400", badTarget, badRec.Code)
		}
	}
}

func TestWebMonitorsRoutesAndProofs(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	actor, ok := srv.sessions.Actor(tok)
	if !ok {
		t.Fatalf("missing session actor")
	}
	profile, ok := srv.sessions.Profile(actor)
	if !ok {
		t.Fatalf("missing profile for %s", actor)
	}
	const issueID = "22222222-2222-4222-8222-222222222222"
	store := &stubMonitorStore{
		monitors: []issues.IssueMonitor{{ActorID: actor, Username: profile.Username}},
	}
	srv.AttachMonitors(store)

	// 401 unauthenticated.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/workspace/issues/" + issueID + "/monitors"},
		{http.MethodGet, "/workspace/issues/" + issueID + "/monitors/candidates"},
		{http.MethodPost, "/workspace/issues/" + issueID + "/monitors"},
		{http.MethodPut, "/workspace/api/issues/" + issueID + "/monitors/bob"},
	} {
		req := httptest.NewRequest(tc.method, testOrigin+tc.path, nil)
		rec := httptest.NewRecorder()
		if !srv.handleMonitorRoute(rec, req) || rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// GET /workspace/issues/{id}/monitors (200).
	getReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/issues/"+issueID+"/monitors", nil)
	getReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	getRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(getRec, getReq) || getRec.Code != http.StatusOK {
		t.Fatalf("GET monitors status = %d, want 200", getRec.Code)
	}
	var listResp struct {
		Monitors []issues.IssueMonitor `json:"monitors"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode monitors response: %v", err)
	}
	if len(listResp.Monitors) != 1 || listResp.Monitors[0].ActorID != actor {
		t.Fatalf("monitors = %+v, want [%s]", listResp.Monitors, actor)
	}

	// 403 bad Origin.
	badOriginReq := httptest.NewRequest(http.MethodPost, testOrigin+"/workspace/issues/"+issueID+"/monitors", bytes.NewBufferString(`{"target":"bob"}`))
	badOriginReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	badOriginReq.Header.Set("Origin", "https://evil.example")
	badOriginRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(badOriginRec, badOriginReq) || badOriginRec.Code != http.StatusForbidden {
		t.Fatalf("bad Origin status = %d, want 403", badOriginRec.Code)
	}

	// 403 duplicate Origin headers.
	dupOriginReq := httptest.NewRequest(http.MethodPost, testOrigin+"/workspace/issues/"+issueID+"/monitors", bytes.NewBufferString(`{"target":"bob"}`))
	dupOriginReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	dupOriginReq.Header.Add("Origin", testOrigin)
	dupOriginReq.Header.Add("Origin", "https://evil.example")
	dupOriginRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(dupOriginRec, dupOriginReq) || dupOriginRec.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin status = %d, want 403", dupOriginRec.Code)
	}

	// Attach purpose-bound proof signer.
	sign := func(a, session, verb, id, target string) string {
		return a + "|" + session + "|" + verb + "|" + id + "|" + target
	}
	srv.AttachMonitorProof(sign)

	// 403 missing proof.
	noProofReq := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/"+issueID+"/monitors/bob", nil)
	noProofReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	noProofReq.Header.Set("Origin", testOrigin)
	noProofRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(noProofRec, noProofReq) || noProofRec.Code != http.StatusForbidden {
		t.Fatalf("missing proof status = %d, want 403", noProofRec.Code)
	}

	// 403 invalid X-Monitor-Proof header (wrong verb/target).
	badProofReq := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/"+issueID+"/monitors/bob", nil)
	badProofReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	badProofReq.Header.Set("Origin", testOrigin)
	badProofReq.Header.Set("X-Monitor-Proof", sign(actor, tok, "stop", issueID, "bob"))
	badProofRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(badProofRec, badProofReq) || badProofRec.Code != http.StatusForbidden {
		t.Fatalf("invalid header proof status = %d, want 403", badProofRec.Code)
	}

	// 403 invalid JSON proof.
	badJSONProofReq := httptest.NewRequest(http.MethodPost, testOrigin+"/workspace/issues/"+issueID+"/monitors", bytes.NewBufferString(`{"target":"bob","action":"stop","proof":"wrong"}`))
	badJSONProofReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	badJSONProofReq.Header.Set("Origin", testOrigin)
	badJSONProofRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(badJSONProofRec, badJSONProofReq) || badJSONProofRec.Code != http.StatusForbidden {
		t.Fatalf("invalid JSON proof status = %d, want 403", badJSONProofRec.Code)
	}

	// 204 valid X-Monitor-Proof header.
	validHeaderReq := httptest.NewRequest(http.MethodPut, testOrigin+"/workspace/api/issues/"+issueID+"/monitors/bob", nil)
	validHeaderReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	validHeaderReq.Header.Set("Origin", testOrigin)
	validHeaderReq.Header.Set("X-Monitor-Proof", sign(actor, tok, "start", issueID, "bob"))
	validHeaderRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(validHeaderRec, validHeaderReq) || validHeaderRec.Code != http.StatusNoContent {
		t.Fatalf("valid header proof status = %d, want 204", validHeaderRec.Code)
	}

	// 204 valid JSON proof.
	validBody, _ := json.Marshal(map[string]string{
		"target": "bob",
		"action": "stop",
		"proof":  sign(actor, tok, "stop", issueID, "bob"),
	})
	validJSONReq := httptest.NewRequest(http.MethodPost, testOrigin+"/workspace/issues/"+issueID+"/monitors", bytes.NewReader(validBody))
	validJSONReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	validJSONReq.Header.Set("Origin", testOrigin)
	validJSONRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(validJSONRec, validJSONReq) || validJSONRec.Code != http.StatusNoContent {
		t.Fatalf("valid JSON proof status = %d, want 204", validJSONRec.Code)
	}

	// GET /workspace/issues/{id}/monitors/candidates (unfiltered and filtered).
	candReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/issues/"+issueID+"/monitors/candidates", nil)
	candReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	candRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(candRec, candReq) || candRec.Code != http.StatusOK {
		t.Fatalf("GET candidates status = %d, want 200", candRec.Code)
	}
	var candResp struct {
		Candidates []issues.IssueMonitor `json:"candidates"`
	}
	if err := json.Unmarshal(candRec.Body.Bytes(), &candResp); err != nil {
		t.Fatalf("decode candidates response: %v", err)
	}
	if len(candResp.Candidates) == 0 || len(candResp.Candidates) > 20 {
		t.Fatalf("candidates count = %d, want 1..20", len(candResp.Candidates))
	}

	filteredReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/issues/"+issueID+"/monitors/candidates?q="+profile.Username, nil)
	filteredReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	filteredRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(filteredRec, filteredReq) || filteredRec.Code != http.StatusOK {
		t.Fatalf("GET filtered candidates status = %d, want 200", filteredRec.Code)
	}
	var filteredResp struct {
		Candidates []issues.IssueMonitor `json:"candidates"`
	}
	if err := json.Unmarshal(filteredRec.Body.Bytes(), &filteredResp); err != nil {
		t.Fatalf("decode filtered candidates: %v", err)
	}
	if len(filteredResp.Candidates) != 1 || filteredResp.Candidates[0].ActorID != actor {
		t.Fatalf("filtered candidates = %+v, want [%s]", filteredResp.Candidates, actor)
	}

	// Candidates verifies issue access via ListMonitors.
	store.listErr = errors.New("not found")
	deniedCandReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/issues/"+issueID+"/monitors/candidates", nil)
	deniedCandReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	deniedCandRec := httptest.NewRecorder()
	if !srv.handleMonitorRoute(deniedCandRec, deniedCandReq) || deniedCandRec.Code != http.StatusNotFound {
		t.Fatalf("denied candidates status = %d, want 404", deniedCandRec.Code)
	}
}
