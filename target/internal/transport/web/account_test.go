package web

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
)

var accountLabel = regexp.MustCompile(`<span id="current-account">([^<]*)</span>`)

func accountFixture(t *testing.T) (*Server, *identity.Service, string, string, *time.Time) {
	t.Helper()
	hash, err := fixtureVerifier()
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_800_000_000, 0)
	s, err := identity.New([]identity.Account{
		{ID: "actor-private-marker-one", Username: "reporter-one", DisplayName: "Pilot <b>One</b>", Verifier: string(hash), Enabled: true},
		{ID: "actor-private-marker-two", Username: "reporter-two", DisplayName: "\u2003\t", Verifier: string(hash), Enabled: true},
	}, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	first, accepted, err := s.Begin("reporter-one", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not seed first verified session")
	}
	second, accepted, err := s.Begin("reporter-two", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not seed second verified session")
	}
	return New(s, testAuthority, testOrigin), s, first, second, &clock
}

// UR-268-0 criterion 64cea53b-02a3-5a0d-bfd3-6cc028a1692e; TestCase 55fdf75c-9046-48d6-b878-6ebad2b3ebbc.
func TestWorkspaceShowsVerifiedAccount(t *testing.T) {
	s, _, first, second, _ := accountFixture(t)
	for _, fixture := range []struct{ session, name string }{{first, "Pilot <b>One</b>"}, {second, "reporter-two"}} {
		page := visit(s, http.MethodGet, "/workspace", "", fixture.session, nil)
		expectResponse(t, page, http.StatusOK, "")
		match := accountLabel.FindStringSubmatch(page.Body.String())
		if len(match) != 2 || html.UnescapeString(match[1]) != fixture.name {
			t.Fatal("missing or incorrect verified account label")
		}
		if !strings.Contains(page.Body.String(), `action="/workspace/sign-out"`) {
			t.Fatal("workspace lost the sign-out control")
		}
	}
}

// SR-325-0 criterion 2f82aa96-f500-5746-8c0f-5befe34610e1; TestCase 314a5377-27ce-44d2-97bc-0d1b2009a1cc.
func TestWorkspaceIdentityIgnoresInputAndHidesSecrets(t *testing.T) {
	s, sessions, first, second, clock := accountFixture(t)
	hash, _ := fixtureVerifier()
	browserPath := "/workspace?username=spoofed&actor=actor-private-marker-two"
	page := visit(s, http.MethodGet, browserPath, "", first, nil)
	expectResponse(t, page, http.StatusOK, "")
	match := accountLabel.FindStringSubmatch(page.Body.String())
	if len(match) != 2 || html.UnescapeString(match[1]) != "Pilot <b>One</b>" {
		t.Fatal("query-bearing workspace lacks the verified account label")
	}
	for _, private := range []string{"actor-private-marker-one", "actor-private-marker-two", first, second, testPassword, string(hash), "spoofed"} {
		if strings.Contains(match[0], private) {
			t.Fatal("account label exposed an identity or credential marker")
		}
	}
	sessions.End(first)
	*clock = clock.Add(8 * time.Hour)
	for _, token := range []string{"", first, second} {
		result := visit(s, http.MethodGet, browserPath, "", token, nil)
		expectResponse(t, result, http.StatusSeeOther, "/workspace/sign-in")
		if accountLabel.MatchString(result.Body.String()) || strings.Contains(result.Body.String(), "reporter-two") ||
			strings.Contains(result.Body.String(), "Pilot") {
			t.Fatal("refusal exposed account data")
		}
	}
}
