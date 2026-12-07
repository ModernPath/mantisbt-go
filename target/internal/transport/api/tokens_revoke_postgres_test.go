package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestCase 0ccffd41-37d1-4de5-8238-25aac09f9368
func TestTokenRevokeIsOwnerOnly(t *testing.T) {
	f := openTokenFixture(t)
	presenting, presentingID := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	_, ownedID := f.seed(t, ownerID, "owned", []string{p1}, allOperations, nil)
	_, foreignID := f.seed(t, otherID, "foreign", []string{p1}, allOperations, nil)
	// SR-350-0 c:85773701 DELETE of one of the caller's tokens returns 204 and deletes its row.
	expectStatus(t, f.bearer(http.MethodDelete, nativeCreate+"/"+ownedID, presenting, ""), http.StatusNoContent, "own token")
	if _, ok := f.row(t, ownedID); ok {
		t.Fatal("revoked token row remains")
	}
	before := f.snapshot(t)
	// SR-350-0 c:85773701 another account's token, an unknown id or an already revoked token returns 404 and removes no row.
	for label, id := range map[string]string{
		"another account": foreignID, "unknown": "b0000000-0000-4000-8000-00000000000b",
		"already revoked": ownedID, "malformed": "not-a-token-id",
	} {
		w := f.bearer(http.MethodDelete, nativeCreate+"/"+id, presenting, "")
		expectStatus(t, w, http.StatusNotFound, "native "+label)
	}
	session := f.signIn(t, "owner")
	for label, id := range map[string]string{"another account": foreignID, "unknown": "b0000000-0000-4000-8000-00000000000b", "already revoked": ownedID} {
		w := f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {id}}, nil)
		expectStatus(t, w, http.StatusNotFound, "settings "+label)
		if !strings.Contains(w.Body.String(), "not found") {
			t.Fatalf("settings %s: missing not-found message in %q", label, w.Body.String())
		}
	}
	if f.snapshot(t) != before {
		t.Fatal("a refused revocation removed a row")
	}
	if _, ok := f.row(t, foreignID); !ok {
		t.Fatal("another account's token was removed")
	}
	if _, ok := f.row(t, presentingID); !ok {
		t.Fatal("presenting token was removed")
	}
}

// TestCase 3799055d-7478-4edc-a01e-d71eaf29d876
func TestTokenRevokeRefusesProtectedAccount(t *testing.T) {
	f := openTokenFixture(t)
	value, valueID := f.seed(t, protectedID, "guarded presenting", []string{p1}, allOperations, nil)
	_, otherTokenID := f.seed(t, protectedID, "guarded other", []string{p1}, allOperations, nil)
	session := f.signIn(t, "guarded")
	before := f.snapshot(t)
	// SR-350-0 c:a02d36c7 revoking a token of a protected account is refused with 403 on both routes and removes no row.
	expectStatus(t, f.bearer(http.MethodDelete, nativeCreate+"/"+otherTokenID, value, ""), http.StatusForbidden, "native protected revoke")
	expectStatus(t, f.bearer(http.MethodDelete, nativeCreate+"/"+valueID, value, ""), http.StatusForbidden, "native protected self revoke")
	expectStatus(t, f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {otherTokenID}}, nil), http.StatusForbidden, "settings protected revoke")
	if f.snapshot(t) != before {
		t.Fatal("a protected revocation removed a row")
	}
}
