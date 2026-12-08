package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

type stubRevisionStore struct {
	fieldCalls []string
	fieldRevs  map[string][]issues.FieldRevision
	noteRevs   []issues.NoteRevision
	err        error
}

func (s *stubRevisionStore) ListIssueFieldRevisions(_ context.Context, _, _, field string, _ int64, limit int) ([]issues.FieldRevision, error) {
	s.fieldCalls = append(s.fieldCalls, field)
	if s.err != nil {
		return nil, s.err
	}
	revs := s.fieldRevs[field]
	if len(revs) > limit {
		return revs[:limit], nil
	}
	return revs, nil
}
func (s *stubRevisionStore) ListNoteRevisions(_ context.Context, _, _, _ string, _ int64, limit int) ([]issues.NoteRevision, error) {
	if s.err != nil {
		return nil, s.err
	}
	if len(s.noteRevs) > limit {
		return s.noteRevs[:limit], nil
	}
	return s.noteRevs, nil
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

	// 4. Malformed query params -> 404.
	for _, qs := range []string{"before=abc", "before=-1", "limit=abc", "limit=0", "limit=-3"} {
		badReq := httptest.NewRequest(http.MethodGet, testOrigin+"/workspace/api/issues/22222222-2222-4222-8222-222222222222/revisions?"+qs, nil)
		badReq.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
		badRec := httptest.NewRecorder()
		if !srv.handleRevisionRoute(badRec, badReq) || badRec.Code != http.StatusNotFound {
			t.Fatalf("malformed query %q status = %d, want 404", qs, badRec.Code)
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
}
