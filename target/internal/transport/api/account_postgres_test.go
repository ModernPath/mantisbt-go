package api_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	identitystore "mantisbtmodern.local/pilot/internal/identity/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/transport/api"
)

const usersMe = "/api/v1/users/me"

func jsonKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	got := make([]string, 0, len(keys))
	for key := range keys {
		got = append(got, key)
	}
	slices.Sort(got)
	return got
}

type meBody struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Token       struct {
		ID        string     `json:"id"`
		Name      string     `json:"name"`
		ExpiresAt *time.Time `json:"expires_at"`
		Scope     struct {
			Projects   []string `json:"projects"`
			Operations []string `json:"operations"`
		} `json:"scope"`
	} `json:"token"`
}

// TestCase 48be322f-6c0f-4e5e-acae-cda9242ec492
func TestUsersMeProjection(t *testing.T) {
	f := openTokenFixture(t)
	expires := f.clock.Now().Add(48 * time.Hour)
	value, id := f.seed(t, ownerID, "integration", []string{p1, p2}, []string{"issue-read"}, &expires)
	_, otherID := f.seed(t, ownerID, "another-of-the-owner", []string{p1}, allOperations, nil)
	narrow, narrowID := f.seed(t, ownerID, "narrow", []string{p2}, []string{"issue-report"}, nil)
	for _, c := range []struct {
		value, id, name string
		projects        []string
		operations      []string
		expires         *time.Time
	}{
		{value, id, "integration", []string{p1, p2}, []string{"issue-read"}, &expires},
		{narrow, narrowID, "narrow", []string{p2}, []string{"issue-report"}, nil},
	} {
		w := f.bearer(http.MethodGet, usersMe, c.value, "")
		// SR-395 c:1ed3ffb4 any active token: 200 with exactly id, username, display_name and token.
		expectStatus(t, w, http.StatusOK, "users/me "+c.name)
		if got := jsonKeys(t, w.Body.Bytes()); !slices.Equal(got, []string{"display_name", "id", "token", "username"}) {
			t.Fatalf("users/me keys %v; want id, username, display_name, token", got)
		}
		var raw struct {
			Token json.RawMessage `json:"token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &raw)
		if got := jsonKeys(t, raw.Token); !slices.Equal(got, []string{"expires_at", "id", "name", "scope"}) {
			t.Fatalf("users/me token keys %v; want id, name, expires_at, scope", got)
		}
		var scope struct {
			Scope json.RawMessage `json:"scope"`
		}
		_ = json.Unmarshal(raw.Token, &scope)
		if got := jsonKeys(t, scope.Scope); !slices.Equal(got, []string{"operations", "projects"}) {
			t.Fatalf("users/me scope keys %v; want projects, operations", got)
		}
		var me meBody
		if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		// SR-395 c:1ed3ffb4 the values are the owner's and the presenting token's own.
		if me.ID != ownerID || me.Username != "owner" || me.DisplayName != "Token Owner" ||
			me.Token.ID != c.id || me.Token.Name != c.name ||
			!sameSet(me.Token.Scope.Projects, c.projects) || !sameSet(me.Token.Scope.Operations, c.operations) {
			t.Fatalf("users/me %s = %+v", c.name, me)
		}
		if (c.expires == nil) != (me.Token.ExpiresAt == nil) || (c.expires != nil && !me.Token.ExpiresAt.Equal(*c.expires)) {
			t.Fatalf("users/me expires_at %v; want %v", me.Token.ExpiresAt, c.expires)
		}
		// SR-395 c:1ed3ffb4 no email, password or verifier, and no other token of the owner.
		body := strings.ToLower(w.Body.String())
		for _, forbidden := range []string{"email", "password", "verifier", "$2a$", "digest", otherID, "another-of-the-owner", strings.ToLower(c.value)} {
			if strings.Contains(body, strings.ToLower(forbidden)) {
				t.Fatalf("users/me body holds %q: %q", forbidden, w.Body.String())
			}
		}
	}
}

// TestCase 006ae025-8b7d-401b-b698-1b95ce4ae4e4
func TestUsersMeDisabledAccount(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, ownerID, "integration", []string{p1}, allOperations, nil)
	expectStatus(t, f.bearer(http.MethodGet, usersMe, value, ""), http.StatusOK, "enabled owner")
	// The owner's account is disabled: the service restarts with the account file marking it disabled.
	hash, err := verifier()
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := identity.New([]identity.Account{
		{ID: ownerID, Username: "owner", DisplayName: "Token Owner", Verifier: string(hash)},
	}, f.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	reader := projectstore.New(f.pool)
	tokens := identity.NewTokenService(accounts, identitystore.NewTokenStore(f.pool), app.TokenProjects{Reader: reader}, rand.Reader)
	f.handler = api.Mount(f.web, api.New(tokens, app.TokenScope{Projects: reader}, authority, api.Options{Profiles: accounts}))
	// SR-395 c:dd5b5c20 the same request then returns 403 account_disabled with no account fields.
	w := f.bearer(http.MethodGet, usersMe, value, "")
	expectEnvelope(t, w, http.StatusForbidden, "account_disabled", nil, "disabled owner")
	for _, field := range []string{"owner", "Token Owner", "integration", ownerID, p1} {
		if strings.Contains(w.Body.String(), field) {
			t.Fatalf("disabled response holds %q: %q", field, w.Body.String())
		}
	}
}
