package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/operations"
)

type stubMailQueueStore struct {
	pending  int
	sent     int
	failed   int
	statsErr error
	testErr  error
	lastTo   string
}

func (s *stubMailQueueStore) ProcessPending(context.Context, int) (int, int, error) {
	return 0, 0, nil
}

func (s *stubMailQueueStore) SendTestEmail(_ context.Context, _, to string) error {
	s.lastTo = to
	return s.testErr
}

func (s *stubMailQueueStore) QueueStats(context.Context, string) (int, int, int, error) {
	if s.statsErr != nil {
		return 0, 0, 0, s.statsErr
	}
	return s.pending, s.sent, s.failed, nil
}

type stubReminderStore struct {
	err            error
	lastIssueID    string
	lastRecipients []string
	lastBody       string
}

func (s *stubReminderStore) EnqueueReminder(_ context.Context, _, issueID string, recipients []string, body string) error {
	s.lastIssueID = issueID
	s.lastRecipients = recipients
	s.lastBody = body
	return s.err
}

func TestWebMailQueueRoutes(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	store := &stubMailQueueStore{pending: 3, sent: 10, failed: 1}
	srv.AttachMailQueue(store)

	// 1. Unauthenticated GET /workspace/admin/mail-queue -> 401.
	reqUnauth := httptest.NewRequest(http.MethodGet, testOrigin+mailQueuePath, nil)
	recUnauth := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recUnauth, reqUnauth) || recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET mail-queue status = %d, want 401", recUnauth.Code)
	}

	// 2. Forbidden GET /workspace/admin/mail-queue -> 403.
	store.statsErr = operations.ErrForbidden
	reqForb := httptest.NewRequest(http.MethodGet, testOrigin+mailQueuePath, nil)
	reqForb.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recForb := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recForb, reqForb) || recForb.Code != http.StatusForbidden {
		t.Fatalf("forbidden GET mail-queue status = %d, want 403", recForb.Code)
	}

	// 3. Success GET /workspace/admin/mail-queue -> 200 with JSON counts.
	store.statsErr = nil
	reqOK := httptest.NewRequest(http.MethodGet, testOrigin+mailQueuePath, nil)
	reqOK.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recOK := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recOK, reqOK) || recOK.Code != http.StatusOK {
		t.Fatalf("GET mail-queue status = %d, want 200", recOK.Code)
	}
	var stats map[string]int
	if err := json.Unmarshal(recOK.Body.Bytes(), &stats); err != nil {
		t.Fatalf("unmarshal stats: %v", err)
	}
	if stats["pending"] != 3 || stats["sent"] != 10 || stats["failed"] != 1 {
		t.Fatalf("stats = %+v, want pending=3 sent=10 failed=1", stats)
	}

	// 4. Unauthenticated POST /workspace/admin/mail-test -> 401.
	reqTestUnauth := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{"to":"ops@example.com"}`))
	recTestUnauth := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recTestUnauth, reqTestUnauth) || recTestUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST mail-test status = %d, want 401", recTestUnauth.Code)
	}

	// 5. Bad origin POST /workspace/admin/mail-test -> 403.
	reqBadOrig := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{"to":"ops@example.com"}`))
	reqBadOrig.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqBadOrig.Header.Set("Origin", "https://evil.example")
	recBadOrig := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recBadOrig, reqBadOrig) || recBadOrig.Code != http.StatusForbidden {
		t.Fatalf("bad origin POST mail-test status = %d, want 403", recBadOrig.Code)
	}

	// 6. Malformed JSON POST /workspace/admin/mail-test -> 400.
	reqBadJSON := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{bad`))
	reqBadJSON.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqBadJSON.Header.Set("Origin", testOrigin)
	recBadJSON := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recBadJSON, reqBadJSON) || recBadJSON.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON POST mail-test status = %d, want 400", recBadJSON.Code)
	}

	// 7. Invalid email POST /workspace/admin/mail-test -> 400.
	store.testErr = operations.ErrInvalidEmail
	reqInvEmail := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{"to":"bad"}`))
	reqInvEmail.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqInvEmail.Header.Set("Origin", testOrigin)
	recInvEmail := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recInvEmail, reqInvEmail) || recInvEmail.Code != http.StatusBadRequest {
		t.Fatalf("invalid email POST mail-test status = %d, want 400", recInvEmail.Code)
	}

	// 8. Forbidden POST /workspace/admin/mail-test -> 403.
	store.testErr = operations.ErrForbidden
	reqTestForb := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{"to":"ops@example.com"}`))
	reqTestForb.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqTestForb.Header.Set("Origin", testOrigin)
	recTestForb := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recTestForb, reqTestForb) || recTestForb.Code != http.StatusForbidden {
		t.Fatalf("forbidden POST mail-test status = %d, want 403", recTestForb.Code)
	}

	// 9. Success POST /workspace/admin/mail-test -> 204.
	store.testErr = nil
	reqTestOK := httptest.NewRequest(http.MethodPost, testOrigin+mailTestPath, bytes.NewBufferString(`{"to":"ops@example.com"}`))
	reqTestOK.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqTestOK.Header.Set("Origin", testOrigin)
	recTestOK := httptest.NewRecorder()
	if !srv.handleMailQueueRoute(recTestOK, reqTestOK) || recTestOK.Code != http.StatusNoContent {
		t.Fatalf("POST mail-test status = %d, want 204", recTestOK.Code)
	}
	if store.lastTo != "ops@example.com" {
		t.Fatalf("lastTo = %q, want %q", store.lastTo, "ops@example.com")
	}
}

func TestWebReminderRoute(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	store := &stubReminderStore{}
	srv.AttachReminders(store)

	targetURL := testOrigin + issueDetailPath + "22222222-2222-4222-8222-222222222222/reminders"

	// 1. Unauthenticated -> 401.
	reqUnauth := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":["bob"],"body":"check"}`))
	recUnauth := httptest.NewRecorder()
	if !srv.handleReminderRoute(recUnauth, reqUnauth) || recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth POST reminder status = %d, want 401", recUnauth.Code)
	}

	// 2. Bad origin -> 403.
	reqBadOrig := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":["bob"],"body":"check"}`))
	reqBadOrig.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqBadOrig.Header.Set("Origin", "https://evil.example")
	recBadOrig := httptest.NewRecorder()
	if !srv.handleReminderRoute(recBadOrig, reqBadOrig) || recBadOrig.Code != http.StatusForbidden {
		t.Fatalf("bad origin POST reminder status = %d, want 403", recBadOrig.Code)
	}

	// 3. Malformed JSON -> 400.
	reqBadJSON := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{bad`))
	reqBadJSON.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqBadJSON.Header.Set("Origin", testOrigin)
	recBadJSON := httptest.NewRecorder()
	if !srv.handleReminderRoute(recBadJSON, reqBadJSON) || recBadJSON.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON POST reminder status = %d, want 400", recBadJSON.Code)
	}

	// 4. ErrReminderForbidden -> 403.
	store.err = issues.ErrReminderForbidden
	reqForb := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":["bob"],"body":"check"}`))
	reqForb.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqForb.Header.Set("Origin", testOrigin)
	recForb := httptest.NewRecorder()
	if !srv.handleReminderRoute(recForb, reqForb) || recForb.Code != http.StatusForbidden {
		t.Fatalf("forbidden POST reminder status = %d, want 403", recForb.Code)
	}

	// 5. ErrInvalidReminder -> 400.
	store.err = issues.ErrInvalidReminder
	reqInv := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":[],"body":""}`))
	reqInv.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqInv.Header.Set("Origin", testOrigin)
	recInv := httptest.NewRecorder()
	if !srv.handleReminderRoute(recInv, reqInv) || recInv.Code != http.StatusBadRequest {
		t.Fatalf("invalid POST reminder status = %d, want 400", recInv.Code)
	}

	// 6. ErrIssueUnavailable -> 404.
	store.err = issues.ErrIssueUnavailable
	reqNotFound := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":["bob"],"body":"check"}`))
	reqNotFound.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqNotFound.Header.Set("Origin", testOrigin)
	recNotFound := httptest.NewRecorder()
	if !srv.handleReminderRoute(recNotFound, reqNotFound) || recNotFound.Code != http.StatusNotFound {
		t.Fatalf("unavailable POST reminder status = %d, want 404", recNotFound.Code)
	}

	// 7. Success -> 204.
	store.err = nil
	reqOK := httptest.NewRequest(http.MethodPost, targetURL, bytes.NewBufferString(`{"recipients":["bob","carol"],"body":"Please review"}`))
	reqOK.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	reqOK.Header.Set("Origin", testOrigin)
	recOK := httptest.NewRecorder()
	if !srv.handleReminderRoute(recOK, reqOK) || recOK.Code != http.StatusNoContent {
		t.Fatalf("POST reminder status = %d, want 204", recOK.Code)
	}
	if store.lastIssueID != "22222222-2222-4222-8222-222222222222" || len(store.lastRecipients) != 2 || store.lastBody != "Please review" {
		t.Fatalf("recorded reminder = (%q, %v, %q)", store.lastIssueID, store.lastRecipients, store.lastBody)
	}
}
