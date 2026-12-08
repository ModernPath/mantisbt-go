package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubRevisionStore struct {
	fieldCalls []string
	fieldRevs  map[string][]issues.FieldRevision
	noteRevs   []issues.NoteRevision
	err        error
}

func (s *stubRevisionStore) ListIssueFieldRevisions(_ context.Context, _, _, field string, before int64, limit int) ([]issues.FieldRevision, error) {
	s.fieldCalls = append(s.fieldCalls, field)
	if s.err != nil {
		return nil, s.err
	}
	var out []issues.FieldRevision
	for _, r := range s.fieldRevs[field] {
		if before <= 0 || r.Version < before {
			out = append(out, r)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}
func (s *stubRevisionStore) ListNoteRevisions(_ context.Context, _, _, _ string, before int64, limit int) ([]issues.NoteRevision, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []issues.NoteRevision
	for _, r := range s.noteRevs {
		if before <= 0 || r.Version < before {
			out = append(out, r)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func TestWebRevisionsRoutes(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	store := &stubRevisionStore{
		fieldRevs: map[string][]issues.FieldRevision{
			"description":            {{Version: 3}, {Version: 2}, {Version: 1}},
			"steps_to_reproduce":     {{Version: 1}},
			"additional_information": {},
		},
		noteRevs: []issues.NoteRevision{{Version: 3}, {Version: 2}, {Version: 1}},
	}
	srv.AttachRevisions(store)

	// 1. Single field with limit=2 -> has_older: true and 2 items returned.
	req := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description&limit=2", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	rec := httptest.NewRecorder()
	if !srv.handleRevisionRoute(rec, req) || rec.Code != http.StatusOK {
		t.Fatalf("GET issue revisions status = %d, want 200", rec.Code)
	}
	var singleResp struct {
		Revisions []issues.FieldRevision `json:"revisions"`
		HasOlder  bool                   `json:"has_older"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &singleResp); err != nil {
		t.Fatalf("unmarshal single field: %v", err)
	}
	if len(singleResp.Revisions) != 2 || !singleResp.HasOlder {
		t.Fatalf("single field resp = %+v, want len=2 has_older=true", singleResp)
	}

	// 2. Overview mode (omitted field) calls description, steps_to_reproduce, additional_information.
	store.fieldCalls = nil
	reqOv := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?limit=2", nil)
	reqOv.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recOv := httptest.NewRecorder()
	if !srv.handleRevisionRoute(recOv, reqOv) || recOv.Code != http.StatusOK {
		t.Fatalf("GET overview revisions status = %d, want 200", recOv.Code)
	}
	if len(store.fieldCalls) != 3 || store.fieldCalls[0] != "description" || store.fieldCalls[1] != "steps_to_reproduce" || store.fieldCalls[2] != "additional_information" {
		t.Fatalf("overview field calls = %v", store.fieldCalls)
	}
	var ovResp struct {
		Fields map[string]struct {
			Revisions []issues.FieldRevision `json:"revisions"`
			HasOlder  bool                   `json:"has_older"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(recOv.Body.Bytes(), &ovResp); err != nil {
		t.Fatalf("unmarshal overview: %v", err)
	}
	if !ovResp.Fields["description"].HasOlder || len(ovResp.Fields["description"].Revisions) != 2 {
		t.Fatalf("overview description = %+v", ovResp.Fields["description"])
	}
	if ovResp.Fields["steps_to_reproduce"].HasOlder || len(ovResp.Fields["steps_to_reproduce"].Revisions) != 1 {
		t.Fatalf("overview steps = %+v", ovResp.Fields["steps_to_reproduce"])
	}
	if len(ovResp.Fields) != 2 {
		t.Fatalf("overview should omit empty fields, got %+v", ovResp.Fields)
	}
	if _, hasAddl := ovResp.Fields["additional_information"]; hasAddl {
		t.Fatalf("overview should omit empty additional_information")
	}

	// 3. Note revisions has_older pagination.
	reqNote := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions?limit=2", nil)
	reqNote.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recNote := httptest.NewRecorder()
	if !srv.handleRevisionRoute(recNote, reqNote) || recNote.Code != http.StatusOK {
		t.Fatalf("GET note revisions status = %d, want 200", recNote.Code)
	}
	var noteResp struct {
		Revisions []issues.NoteRevision `json:"revisions"`
		HasOlder  bool                  `json:"has_older"`
	}
	if err := json.Unmarshal(recNote.Body.Bytes(), &noteResp); err != nil || len(noteResp.Revisions) != 2 || !noteResp.HasOlder {
		t.Fatalf("note resp = %+v, err=%v", noteResp, err)
	}

	// 4. Malformed, duplicate, and conflicting query params -> 404.
	for _, qs := range []string{
		"before=abc", "before=-1", "limit=abc", "limit=0", "limit=-3",
		"revision=abc", "revision=0", "revision=-2", "revision=",
		"before=2&revision=1", "before=0&revision=1",
		"field=description&field=steps_to_reproduce",
		"before=2&before=3", "limit=1&limit=2", "revision=1&revision=2",
	} {
		badReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?"+qs, nil)
		badReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		badRec := httptest.NewRecorder()
		if !srv.handleRevisionRoute(badRec, badReq) || badRec.Code != http.StatusNotFound || strings.TrimSpace(badRec.Body.String()) != "Issue unavailable." {
			t.Fatalf("malformed query %q status = %d body = %q, want 404 Issue unavailable.", qs, badRec.Code, badRec.Body.String())
		}
	}

	// 4b. revision=<n> selector -> 200 on single field, omitted field, and note route; 404 when missing.
	reqRevField := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description&revision=2", nil)
	reqRevField.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recRevField := httptest.NewRecorder()
	if !srv.handleRevisionRoute(recRevField, reqRevField) || recRevField.Code != http.StatusOK {
		t.Fatalf("GET field revision=2 status = %d, want 200", recRevField.Code)
	}
	var revFieldResp struct {
		Revisions []issues.FieldRevision `json:"revisions"`
		HasOlder  bool                   `json:"has_older"`
	}
	if err := json.Unmarshal(recRevField.Body.Bytes(), &revFieldResp); err != nil || len(revFieldResp.Revisions) != 1 || revFieldResp.Revisions[0].Version != 2 {
		t.Fatalf("field revision=2 resp = %+v, err=%v", revFieldResp, err)
	}

	reqRevOv := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?revision=2", nil)
	reqRevOv.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recRevOv := httptest.NewRecorder()
	if !srv.handleRevisionRoute(recRevOv, reqRevOv) || recRevOv.Code != http.StatusOK {
		t.Fatalf("GET overview revision=2 status = %d, want 200", recRevOv.Code)
	}
	var revOvResp struct {
		Fields map[string]struct {
			Revisions []issues.FieldRevision `json:"revisions"`
			HasOlder  bool                   `json:"has_older"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(recRevOv.Body.Bytes(), &revOvResp); err != nil || len(revOvResp.Fields) != 1 || len(revOvResp.Fields["description"].Revisions) != 1 || revOvResp.Fields["description"].Revisions[0].Version != 2 {
		t.Fatalf("overview revision=2 resp = %+v, err=%v", revOvResp, err)
	}

	reqRevNote := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions?revision=2", nil)
	reqRevNote.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	recRevNote := httptest.NewRecorder()
	if !srv.handleRevisionRoute(recRevNote, reqRevNote) || recRevNote.Code != http.StatusOK {
		t.Fatalf("GET note revision=2 status = %d, want 200", recRevNote.Code)
	}
	var revNoteResp struct {
		Revisions []issues.NoteRevision `json:"revisions"`
		HasOlder  bool                  `json:"has_older"`
	}
	if err := json.Unmarshal(recRevNote.Body.Bytes(), &revNoteResp); err != nil || len(revNoteResp.Revisions) != 1 || revNoteResp.Revisions[0].Version != 2 {
		t.Fatalf("note revision=2 resp = %+v, err=%v", revNoteResp, err)
	}

	for _, missingTarget := range []string{
		testOrigin + "/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description&revision=99",
		testOrigin + "/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?revision=99",
		testOrigin + "/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions?revision=99",
	} {
		missReq := httptest.NewRequest(http.MethodGet, missingTarget, nil)
		missReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		missRec := httptest.NewRecorder()
		if !srv.handleRevisionRoute(missRec, missReq) || missRec.Code != http.StatusNotFound {
			t.Fatalf("missing revision %s status = %d, want 404", missingTarget, missRec.Code)
		}
	}

	// 5. Unauthenticated request -> 401.
	req2 := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions", nil)
	rec2 := httptest.NewRecorder()
	if !srv.handleRevisionRoute(rec2, req2) || rec2.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET note revisions status = %d, want 401", rec2.Code)
	}

	// 6. ErrRevisionForbidden -> 404 Issue unavailable. (uniform non-disclosure).
	store.err = issues.ErrRevisionForbidden
	for _, target := range []string{
		testOrigin + "/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description",
		testOrigin + "/workspace/api/issues/22222222-2222-4222-8222-222222222222/notes/33333333-3333-4333-8333-333333333333/revisions",
	} {
		forbReq := httptest.NewRequest(http.MethodGet, target, nil)
		forbReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		forbRec := httptest.NewRecorder()
		if !srv.handleRevisionRoute(forbRec, forbReq) || forbRec.Code != http.StatusNotFound || strings.TrimSpace(forbRec.Body.String()) != "Issue unavailable." {
			t.Fatalf("forbidden %s status = %d body = %q, want 404 Issue unavailable.", target, forbRec.Code, forbRec.Body.String())
		}
	}

	// 7. FormatRevisionTime formatting, timezone conversion, and nil handling.
	t.Run("FormatRevisionTime", func(t *testing.T) {
		utcTime := time.Date(2026, 7, 15, 10, 30, 0, 0, time.UTC)
		if got := issues.FormatRevisionTime(nil, "Y-m-d H:i", "Europe/Helsinki"); got != "Unavailable" {
			t.Fatalf("nil time = %q, want Unavailable", got)
		}
		// Europe/Helsinki is UTC+3 in July (EEST).
		if got := issues.FormatRevisionTime(&utcTime, "Y-m-d H:i", "Europe/Helsinki"); got != "2026-07-15 13:30" {
			t.Fatalf("Y-m-d H:i Helsinki = %q, want 2026-07-15 13:30", got)
		}
		if got := issues.FormatRevisionTime(&utcTime, "Y/m/d H:i", "Europe/Helsinki"); got != "2026/07/15 13:30" {
			t.Fatalf("Y/m/d H:i Helsinki = %q, want 2026/07/15 13:30", got)
		}
		if got := issues.FormatRevisionTime(&utcTime, "Y-m-d H:i", "Invalid/Zone"); got != "2026-07-15 10:30" {
			t.Fatalf("invalid TZ fallback = %q, want 2026-07-15 10:30", got)
		}
	})

	// 8. HTML revision view via ?format=html returns <table> and Older revisions link.
	t.Run("HTMLRevisionView", func(t *testing.T) {
		store.err = nil
		ts := time.Date(2026, 7, 15, 10, 30, 0, 0, time.UTC)
		store.fieldRevs["description"] = []issues.FieldRevision{
			{Version: 3, Body: "<script>alert(1)</script>", OccurredAt: &ts, Provenance: "web"},
			{Version: 2, Body: "v2 body", OccurredAt: &ts, Provenance: "web"},
			{Version: 1, Body: "v1 body", OccurredAt: &ts, Provenance: "web"},
		}
		reqHTML := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description&limit=2&format=html", nil)
		reqHTML.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		recHTML := httptest.NewRecorder()
		if !srv.handleRevisionRoute(recHTML, reqHTML) || recHTML.Code != http.StatusOK {
			t.Fatalf("GET HTML revisions status = %d, want 200", recHTML.Code)
		}
		if ct := recHTML.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
			t.Fatalf("Content-Type = %q, want text/html", ct)
		}
		body := recHTML.Body.String()
		if !strings.Contains(body, "<table>") || !strings.Contains(body, "</table>") {
			t.Fatalf("HTML response missing <table>: %q", body)
		}
		if !strings.Contains(body, "Older revisions") {
			t.Fatalf("HTML response missing Older revisions link: %q", body)
		}
		if !strings.Contains(body, `<time datetime="2026-07-15T10:30:00Z">2026-07-15 10:30</time>`) {
			t.Fatalf("HTML response missing <time datetime=...> formatted timestamp: %q", body)
		}
		if !strings.Contains(body, "<td>Unavailable</td>") {
			t.Fatalf("HTML response missing Unavailable actor for nil ActorID: %q", body)
		}
		if strings.Contains(body, "Newest revisions") {
			t.Fatalf("HTML response should not include Newest revisions when before=0: %q", body)
		}
		if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Fatalf("HTML response did not escape body: %q", body)
		}

		reqOlder := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?field=description&before=3&limit=2&format=html&date_format=Y%2Fm%2Fd+H%3Ai&tz=Europe%2FHelsinki", nil)
		reqOlder.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		recOlder := httptest.NewRecorder()
		if !srv.handleRevisionRoute(recOlder, reqOlder) || recOlder.Code != http.StatusOK {
			t.Fatalf("GET HTML older revisions status = %d, want 200", recOlder.Code)
		}
		olderBody := recOlder.Body.String()
		if !strings.Contains(olderBody, `">Newest revisions</a>`) {
			t.Fatalf("HTML response missing Newest revisions link when before > 0: %q", olderBody)
		}
		if !strings.Contains(olderBody, `<time datetime="2026-07-15T10:30:00Z">2026/07/15 13:30</time>`) {
			t.Fatalf("HTML response missing custom date_format/tz <time> element: %q", olderBody)
		}
	})
}
