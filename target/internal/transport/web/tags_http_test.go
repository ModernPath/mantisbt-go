package web

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
)

func newUnitWebServer(t *testing.T) (*Server, string) {
	t.Helper()
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := identity.New([]identity.Account{
		{ID: "alice", Username: "alice", DisplayName: "Alice", Verifier: string(hash), Enabled: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tok, ok, _ := sessions.Begin("alice", testPassword, "")
	if !ok {
		t.Fatal("Begin alice failed")
	}
	return New(sessions, testAuthority, testOrigin), tok
}

type stubTagStore struct {
	tags      []issues.Tag
	issueTags []issues.IssueTag
}

func (s *stubTagStore) ListAuthorizedTags(context.Context, string, string) ([]issues.Tag, error) {
	return s.tags, nil
}
func (s *stubTagStore) ListIssueTags(context.Context, string, string) ([]issues.IssueTag, error) {
	return s.issueTags, nil
}
func (s *stubTagStore) CreateTag(_ context.Context, actor, name, desc string) (issues.Tag, error) {
	return issues.Tag{ID: "11111111-1111-4111-8111-111111111111", Name: name, Description: desc, CreatedBy: actor, CreatedAt: time.Now()}, nil
}
func (s *stubTagStore) UpdateTag(_ context.Context, actor, id, name, desc string) (issues.Tag, error) {
	return issues.Tag{ID: id, Name: name, Description: desc, CreatedBy: actor, CreatedAt: time.Now()}, nil
}
func (s *stubTagStore) RetireTag(context.Context, string, string) error { return nil }
func (s *stubTagStore) AttachIssueTags(context.Context, string, string, []string) ([]issues.IssueTag, error) {
	return s.issueTags, nil
}
func (s *stubTagStore) DetachIssueTag(context.Context, string, string, string) error { return nil }

func TestWebTagsOriginAndAuth(t *testing.T) {
	srv, tok := newUnitWebServer(t)
	srv.AttachTags(&stubTagStore{})

	// Unauthenticated PATCH returns 401.
	req := httptest.NewRequest(http.MethodPatch, testOrigin+"/workspace/tags/11111111-1111-4111-8111-111111111111", bytes.NewBufferString(`{"name":"a"}`))
	rec := httptest.NewRecorder()
	if !srv.handleTagsRoute(rec, req) || rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth PATCH status = %d, want 401", rec.Code)
	}

	// Bad Origin on POST returns 403.
	req2 := httptest.NewRequest(http.MethodPost, testOrigin+"/workspace/tags", bytes.NewBufferString(`{"name":"sec"}`))
	req2.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req2.Header.Set("Origin", "https://evil.example")
	rec2 := httptest.NewRecorder()
	if !srv.handleTagsRoute(rec2, req2) || rec2.Code != http.StatusForbidden {
		t.Fatalf("bad Origin POST status = %d, want 403", rec2.Code)
	}

	// Valid Origin on Inspector attach returns 200.
	req3 := httptest.NewRequest(http.MethodPost, testOrigin+issueDetailPath+"22222222-2222-4222-8222-222222222222/tags", bytes.NewBufferString(`{"names":["sec"]}`))
	req3.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req3.Header.Set("Origin", testOrigin)
	rec3 := httptest.NewRecorder()
	if !srv.handleTagsRoute(rec3, req3) || rec3.Code != http.StatusOK {
		t.Fatalf("valid attach status = %d, want 200", rec3.Code)
	}
}
