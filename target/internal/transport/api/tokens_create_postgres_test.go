package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

var allOperations = []string{"issue-read", "issue-report"}

// TestCase d13fc840-8d72-472a-b232-c54d1a4a4154
func TestNativeTokenCreateForCurrentAccount(t *testing.T) {
	f := openTokenFixture(t)
	presenting, _ := f.seed(t, ownerID, "presenting", []string{p1, p2}, allOperations, nil)
	expires := f.clock.Now().Add(48 * time.Hour)
	body := fmt.Sprintf(`{"name":"ci","scope":{"projects":[%q],"operations":["issue-read"]},"expires_at":%q}`, p1, expires.Format(time.RFC3339))
	w := f.bearer(http.MethodPost, nativeCreate, presenting, body)
	// UR-288-0 c:a713b099 returns 201 with id, name, token, scope, expires_at and user.
	created := decodeCreated(t, w)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil || len(keys) != 6 {
		t.Fatalf("create response keys %v; want id, name, token, scope, expires_at, user", keys)
	}
	if w.Header().Get("Cache-Control") != nativeExpectedCacheControl || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("create response headers %v", w.Header())
	}
	if created.Name != "ci" || created.User.ID != ownerID || created.User.Name != "owner" || len(created.Token) != 43 ||
		!sameSet(created.Scope.Projects, []string{p1}) || !sameSet(created.Scope.Operations, []string{"issue-read"}) ||
		created.ExpiresAt == nil || !created.ExpiresAt.Equal(expires) {
		t.Fatalf("unexpected created token %+v", created)
	}
	if _, ok := f.row(t, created.ID); !ok {
		t.Fatal("created token id is not stored")
	}
	// UR-288-0 c:a713b099 the returned value authenticates the next native request as the same account.
	next := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, created.Token, `{"name":"from the new token"}`))
	if next.User.ID != ownerID || next.ExpiresAt == nil || !next.ExpiresAt.Equal(expires) {
		t.Fatalf("returned value did not authenticate as the owner: %+v", next)
	}
	// UR-288-0 c:a713b099 expires_at is null when the token has none.
	none := f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"no expiry"}`)
	var raw map[string]json.RawMessage
	if decodeCreated(t, none); json.Unmarshal(none.Body.Bytes(), &raw) != nil || string(raw["expires_at"]) != "null" {
		t.Fatalf("expires_at without expiry = %s; want null", raw["expires_at"])
	}
}

// TestCase 2f19de74-eadb-4374-83ed-f959d0ae435d
func TestTokenCreateStoresOnlyDigestAndMetadata(t *testing.T) {
	f := openTokenFixture(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	session := f.signIn(t, "owner")
	now := f.clock.Now()

	w, browserValue := f.settingsCreate(t, session, url.Values{"token_name": {"browser"}})
	expectStatus(t, w, http.StatusOK, "settings create")
	if browserValue == "" {
		t.Fatal("settings create did not show the token value")
	}
	// SR-351-0 c:40c9e9f8 one row with digest, owner, name, scope, resolved expiry (none on the settings page) and creation time.
	row := f.rowNamed(t, ownerID, "browser")
	if row.Digest != digestOf(browserValue) || !sameSet(row.Projects, []string{p1, p2}) ||
		!sameSet(row.Operations, allOperations) || row.ExpiresAt != nil || !row.CreatedAt.Equal(now) || row.LastUsedAt != nil {
		t.Fatalf("settings-created row %+v", row)
	}

	expiring := now.Add(72 * time.Hour)
	presenting, _ := f.seed(t, ownerID, "presenting", []string{p1}, []string{"issue-read"}, &expiring)
	// SR-351-0 c:40c9e9f8 a native create with no expires_at stores the presenting token's expiry.
	copied := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"copied"}`))
	row = f.rowNamed(t, ownerID, "copied")
	if row.Digest != digestOf(copied.Token) || row.ExpiresAt == nil || !row.ExpiresAt.Equal(expiring) ||
		!sameSet(row.Projects, []string{p1}) || !sameSet(row.Operations, []string{"issue-read"}) || !row.CreatedAt.Equal(now) {
		t.Fatalf("native-created row %+v", row)
	}
	chosen := now.Add(24 * time.Hour)
	earlier := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting,
		fmt.Sprintf(`{"name":"earlier","expires_at":%q}`, chosen.Format(time.RFC3339))))
	if row = f.rowNamed(t, ownerID, "earlier"); row.ExpiresAt == nil || !row.ExpiresAt.Equal(chosen) {
		t.Fatalf("chosen expiry not stored: %+v", row)
	}

	// SR-351-0 c:40c9e9f8 the value appears in no table, no log line and no later response.
	later := []string{
		f.browser(http.MethodGet, settingsPath, session, nil, nil).Body.String(),
		f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"later"}`).Body.String(),
		f.bearer(http.MethodDelete, nativeCreate+"/"+earlier.ID, presenting, "").Body.String(),
	}
	for _, value := range []string{browserValue, copied.Token, earlier.Token} {
		var tables int
		err := f.admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_catalog.pg_tables WHERE schemaname=$1`, f.schema).Scan(&tables)
		if err != nil || tables < 2 {
			t.Fatalf("could not enumerate tables: %v", err)
		}
		rows, err := f.admin.Query(context.Background(), `SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname=$1`, f.schema)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		rows.Close()
		for _, table := range names {
			var hits int
			query := fmt.Sprintf(`SELECT count(*) FROM %s.%s t WHERE t::text LIKE '%%' || $1 || '%%'`, f.schema, table)
			if err := f.admin.QueryRow(context.Background(), query, value).Scan(&hits); err != nil || hits != 0 {
				t.Fatalf("token value found in table %s (%d, %v)", table, hits, err)
			}
		}
		if strings.Contains(logs.String(), value) {
			t.Fatal("token value written to the application log")
		}
		for _, body := range later {
			if strings.Contains(body, value) {
				t.Fatal("token value shown in a later response")
			}
		}
	}
}

// TestCase 45724898-e5c6-4d5d-aaaf-1d48935f10e9
func TestTokenCreateNamesAndValidates(t *testing.T) {
	f := openTokenFixture(t)
	presenting, _ := f.seed(t, ownerID, "presenting", []string{p1, p2}, allOperations, nil)
	session := f.signIn(t, "owner")
	base := "owner created on 2027-01-15 10:30 UTC"
	// SR-351-0 c:531b599c a blank name becomes "<username> created on <date and time>" with " 2", " 3" while taken.
	for i, body := range []string{`{"name":""}`, `{"name":"   "}`, ``} {
		want := base
		if i > 0 {
			want = fmt.Sprintf("%s %d", base, i+1)
		}
		if created := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, body)); created.Name != want {
			t.Fatalf("generated name %q; want %q", created.Name, want)
		}
	}
	w, _ := f.settingsCreate(t, session, url.Values{"token_name": {"  "}})
	expectStatus(t, w, http.StatusOK, "settings blank name")
	f.rowNamed(t, ownerID, base+" 4")

	// SR-351-0 c:531b599c concurrent blank names each take the next free suffix.
	var wg sync.WaitGroup
	names := make(chan string, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":""}`)
			var created createdToken
			if w.Code == http.StatusCreated && json.Unmarshal(w.Body.Bytes(), &created) == nil {
				names <- created.Name
			} else {
				names <- fmt.Sprintf("status %d", w.Code)
			}
		}()
	}
	wg.Wait()
	close(names)
	seen := map[string]bool{}
	for name := range names {
		seen[name] = true
	}
	for i := 5; i <= 10; i++ {
		if !seen[fmt.Sprintf("%s %d", base, i)] {
			t.Fatalf("concurrent blank names %v; want suffixes 5 to 10", seen)
		}
	}

	// SR-351-0 c:531b599c a trimmed name of 128 characters is accepted.
	max := strings.Repeat("X", 128)
	if created := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":" `+max+` "}`)); created.Name != max {
		t.Fatalf("trimmed 128-character name stored as %q", created.Name)
	}
	decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"taken"}`))

	// SR-351-0 c:531b599c a duplicate after trimming or a name over 128 characters is refused with 400 and creates no token.
	longValue, _ := f.seed(t, longID, "long presenting", []string{p1}, allOperations, nil)
	before := f.snapshot(t)
	for _, name := range []string{"  taken  ", strings.Repeat("X", 129), " " + max} {
		encoded, _ := json.Marshal(map[string]string{"name": name})
		expectStatus(t, f.bearer(http.MethodPost, nativeCreate, presenting, string(encoded)), http.StatusBadRequest, "native name "+name[:5])
		w, value := f.settingsCreate(t, session, url.Values{"token_name": {name}})
		expectStatus(t, w, http.StatusBadRequest, "settings name "+name[:5])
		if value != "" {
			t.Fatal("refused settings create showed a token value")
		}
	}
	// A generated name longer than 128 characters is refused like a long chosen name (legacy ERROR_FIELD_TOO_LONG).
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, longValue, `{}`), http.StatusBadRequest, "generated name too long")
	if after := f.snapshot(t); after != before {
		t.Fatal("a refused create changed the stored tokens")
	}
}

// TestCase 21a2e678-1c6f-467e-b55e-7ee685911800
func TestTokenCreateRefusesProtectedAccount(t *testing.T) {
	f := openTokenFixture(t)
	value, _ := f.seed(t, protectedID, "guarded presenting", []string{p1}, allOperations, nil)
	session := f.signIn(t, "guarded")
	before := f.snapshot(t)
	// SR-351-0 c:4cba73fc a protected account is refused with 403 on the native route and the settings page.
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, value, `{"name":"protected change"}`), http.StatusForbidden, "native protected create")
	w, issued := f.settingsCreate(t, session, url.Values{"token_name": {"protected change"}})
	expectStatus(t, w, http.StatusForbidden, "settings protected create")
	if issued != "" {
		t.Fatal("protected create showed a token value")
	}
	if f.snapshot(t) != before {
		t.Fatal("a protected create changed the stored tokens")
	}
	// An unprotected owner still creates tokens.
	decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, func() string {
		v, _ := f.seed(t, ownerID, "owner presenting", []string{p1}, allOperations, nil)
		return v
	}(), `{"name":"allowed"}`))
}

// TestCase 8ca3d729-9014-4d9c-ac74-8487ab354685
func TestTokenCreateRecordsScopeWithDefaults(t *testing.T) {
	f := openTokenFixture(t)
	session := f.signIn(t, "owner")
	// SR-351-0 c:f9b7f369 settings defaults per part: unchosen projects give every visible project, unchosen operations both.
	for _, test := range []struct {
		name       string
		form       url.Values
		projects   []string
		operations []string
	}{
		{"defaults", url.Values{}, []string{p1, p2}, allOperations},
		{"projects chosen", url.Values{"project": {p1}}, []string{p1}, allOperations},
		{"operations chosen", url.Values{"operation": {"issue-report"}}, []string{p1, p2}, []string{"issue-report"}},
		{"both chosen", url.Values{"project": {p2}, "operation": {"issue-read"}}, []string{p2}, []string{"issue-read"}},
	} {
		test.form.Set("token_name", test.name)
		w, value := f.settingsCreate(t, session, test.form)
		expectStatus(t, w, http.StatusOK, test.name)
		row := f.rowNamed(t, ownerID, test.name)
		if value == "" || !sameSet(row.Projects, test.projects) || !sameSet(row.Operations, test.operations) {
			t.Fatalf("%s: stored scope %v %v; want %v %v", test.name, row.Projects, row.Operations, test.projects, test.operations)
		}
	}

	before := f.snapshot(t)
	// SR-351-0 c:f9b7f369 settings checks: (1) malformed input 400, (2) invisible project 400, (4) empty project set 400.
	for _, form := range []url.Values{
		{"token_name": {"bad op"}, "operation": {"issue-delete"}, "project": {p3}},
		{"token_name": {"bad project"}, "project": {"not-a-uuid"}},
		{"token_name": {"bad expiry"}, "expires_at": {"tomorrow"}, "project": {p3}},
		{"token_name": {"invisible"}, "project": {p3}},
		{"token_name": {"disabled project"}, "project": {p4}},
		{"token_name": {"unknown field"}, "colour": {"red"}},
	} {
		w, _ := f.settingsCreate(t, session, form)
		expectStatus(t, w, http.StatusBadRequest, form.Get("token_name"))
	}
	lonely := f.signIn(t, "other")
	w, _ := f.settingsCreate(t, lonely, url.Values{"token_name": {"nothing visible"}})
	expectStatus(t, w, http.StatusBadRequest, "empty project set")
	w, _ = f.settingsCreate(t, lonely, url.Values{"token_name": {"nothing visible"}, "project": {p3}})
	expectStatus(t, w, http.StatusBadRequest, "invisible before empty")

	// SR-351-0 c:f9b7f369 native order: 400 validation, then 400 invisible project, then 403 insufficient_scope, then 400 empty set.
	narrow, _ := f.seed(t, ownerID, "narrow", []string{p1}, []string{"issue-read"}, nil)
	before = f.snapshot(t)
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		fmt.Sprintf(`{"scope":{"projects":[%q],"operations":["issue-delete"]}}`, p2)), http.StatusBadRequest, "unknown operation before scope")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		`{"scope":{"projects":["A1000000-0000-4000-8000-000000000001"]}}`), http.StatusBadRequest, "malformed project id")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		fmt.Sprintf(`{"scope":{"projects":[%q]},"expires_at":"soon"}`, p2)), http.StatusBadRequest, "invalid expiry before scope")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		fmt.Sprintf(`{"scope":{"projects":[%q]}}`, p3)), http.StatusBadRequest, "invisible project before scope")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow, `{"scope":`), http.StatusBadRequest, "malformed body")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow, `{"unknown":1}`), http.StatusBadRequest, "unknown field")
	expectInsufficientScope(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		fmt.Sprintf(`{"scope":{"projects":[%q]}}`, p2)), "visible project outside the presenting token")
	f.exec(t, "DELETE FROM "+f.schema+".project_members WHERE project_id='"+p1+"' AND actor_id='"+ownerID+"'")
	expectInsufficientScope(t, f.bearer(http.MethodPost, nativeCreate, narrow,
		`{"scope":{"operations":["issue-report"]}}`), "scope before empty set")
	expectStatus(t, f.bearer(http.MethodPost, nativeCreate, narrow, `{}`), http.StatusBadRequest, "empty resulting project set")
	if f.snapshot(t) != before {
		t.Fatal("a refused create created a token")
	}
}

// TestCase 5888fbd5-0aef-4c9a-bc31-2f9a0bf1fdbd
func TestTokenCreateValidatesOptionalExpiry(t *testing.T) {
	f := openTokenFixture(t)
	session := f.signIn(t, "owner")
	now := f.clock.Now()
	// SR-351-0 c:f0baf098 the settings expiry is a UTC date and time (YYYY-MM-DDTHH:MM); without one the token does not expire.
	w, _ := f.settingsCreate(t, session, url.Values{"token_name": {"dated"}, "expires_at": {"2027-01-20T09:00"}})
	expectStatus(t, w, http.StatusOK, "settings expiry")
	if row := f.rowNamed(t, ownerID, "dated"); row.ExpiresAt == nil || !row.ExpiresAt.Equal(time.Date(2027, 1, 20, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("settings expiry stored as %v", row.ExpiresAt)
	}
	w, _ = f.settingsCreate(t, session, url.Values{"token_name": {"undated"}, "expires_at": {""}})
	expectStatus(t, w, http.StatusOK, "settings without expiry")
	if row := f.rowNamed(t, ownerID, "undated"); row.ExpiresAt != nil {
		t.Fatalf("settings token without expiry stored %v", row.ExpiresAt)
	}
	presenting, _ := f.seed(t, ownerID, "presenting", []string{p1}, allOperations, nil)
	// SR-351-0 c:f0baf098 a native token without expires_at gets the presenting token's expiry, here none.
	decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"native undated"}`))
	if row := f.rowNamed(t, ownerID, "native undated"); row.ExpiresAt != nil {
		t.Fatalf("native token without expiry stored %v", row.ExpiresAt)
	}
	later := now.Add(30 * 24 * time.Hour)
	decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, presenting, fmt.Sprintf(`{"name":"native dated","expires_at":%q}`, later.Format(time.RFC3339))))
	if row := f.rowNamed(t, ownerID, "native dated"); row.ExpiresAt == nil || !row.ExpiresAt.Equal(later) {
		t.Fatalf("native expiry stored as %v", row.ExpiresAt)
	}

	// SR-351-0 c:f0baf098 an invalid expiry, or one not later than creation, is refused with 400 on both routes.
	before := f.snapshot(t)
	for _, value := range []string{"never", "2027-01-15T10:30", "2027-01-15T10:29", "2027-13-01T00:00", "2027-01-20T09:00Z"} {
		w, issued := f.settingsCreate(t, session, url.Values{"token_name": {"refused " + value}, "expires_at": {value}})
		expectStatus(t, w, http.StatusBadRequest, "settings expiry "+value)
		if issued != "" {
			t.Fatal("refused create showed a value")
		}
	}
	for _, value := range []string{`"never"`, `"2027-01-15T10:30:00Z"`, `"2027-01-15T09:00:00Z"`, `"2027-01-20"`, `5`, `true`} {
		expectStatus(t, f.bearer(http.MethodPost, nativeCreate, presenting, `{"name":"refused","expires_at":`+value+`}`), http.StatusBadRequest, "native expiry "+value)
	}
	if f.snapshot(t) != before {
		t.Fatal("a refused expiry created a token")
	}
}

// TestCase 59aba413-8154-4c8c-9ae9-1dfea22817b4
func TestNativeTokenCreateIsLimitedToPresentingScope(t *testing.T) {
	f := openTokenFixture(t)
	expires := f.clock.Now().Add(10 * 24 * time.Hour)
	wide, _ := f.seed(t, ownerID, "wide", []string{p1, p2}, allOperations, &expires)
	// SR-351-0 c:b067c685 omitted or empty projects and operations copy the presenting token's; omitted expires_at copies its expiry.
	for _, body := range []string{`{"name":"omitted"}`, `{"name":"empty","scope":{"projects":[],"operations":[]}}`} {
		created := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, wide, body))
		if !sameSet(created.Scope.Projects, []string{p1, p2}) || !sameSet(created.Scope.Operations, allOperations) ||
			created.ExpiresAt == nil || !created.ExpiresAt.Equal(expires) {
			t.Fatalf("%s: copied scope %+v", body, created)
		}
	}
	narrower := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, wide, fmt.Sprintf(
		`{"name":"narrower","scope":{"projects":[%q],"operations":["issue-read"]},"expires_at":%q}`, p2, expires.Add(-time.Hour).Format(time.RFC3339))))
	if !sameSet(narrower.Scope.Projects, []string{p2}) || !sameSet(narrower.Scope.Operations, []string{"issue-read"}) {
		t.Fatalf("narrower scope %+v", narrower.Scope)
	}

	// SR-351-0 c:b067c685 an omitted projects part keeps only the projects the owner can see at creation.
	f.exec(t, "DELETE FROM "+f.schema+".project_members WHERE project_id='"+p2+"' AND actor_id='"+ownerID+"'")
	visibleOnly := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, wide, `{"name":"visible only"}`))
	if !sameSet(visibleOnly.Scope.Projects, []string{p1}) {
		t.Fatalf("copied projects %v; want only the visible one", visibleOnly.Scope.Projects)
	}
	f.exec(t, "INSERT INTO "+f.schema+".project_members (project_id, actor_id) VALUES ('"+p2+"', '"+ownerID+"')")

	// SR-351-0 c:b067c685 a wider project, operation or expiry is refused with 403 insufficient_scope and creates no token.
	narrow, narrowID := f.seed(t, ownerID, "narrow", []string{p1}, []string{"issue-read"}, &expires)
	before := f.snapshot(t)
	for label, body := range map[string]string{
		"wider project":   fmt.Sprintf(`{"scope":{"projects":[%q,%q]}}`, p1, p2),
		"wider operation": `{"scope":{"operations":["issue-read","issue-report"]}}`,
		"later expiry":    fmt.Sprintf(`{"expires_at":%q}`, expires.Add(time.Second).Format(time.RFC3339)),
		"no expiry":       `{"expires_at":null}`,
	} {
		expectInsufficientScope(t, f.bearer(http.MethodPost, nativeCreate, narrow, body), label)
	}
	if f.snapshot(t) != before {
		t.Fatal("a refused create created a token")
	}
	// A presenting token without expiry may ask for none explicitly.
	undated, _ := f.seed(t, ownerID, "undated", []string{p1}, allOperations, nil)
	if created := decodeCreated(t, f.bearer(http.MethodPost, nativeCreate, undated, `{"name":"explicit none","expires_at":null}`)); created.ExpiresAt != nil {
		t.Fatalf("explicit null stored %v", created.ExpiresAt)
	}
	// SR-351-0 c:b067c685 DELETE stays allowed for any of the owner's tokens, also a wider one.
	_, wideID := f.seed(t, ownerID, "wider still", []string{p1, p2}, allOperations, nil)
	expectStatus(t, f.bearer(http.MethodDelete, nativeCreate+"/"+wideID, narrow, ""), http.StatusNoContent, "narrow token revokes a wider token")
	if _, ok := f.row(t, narrowID); !ok {
		t.Fatal("presenting token removed")
	}
}

// TestCase 14b1b24f-942f-4dce-8288-da69fca3731b
func TestTokenSettingsMutationsRequireSameOrigin(t *testing.T) {
	f := openTokenFixture(t)
	session := f.signIn(t, "owner")
	_, id := f.seed(t, ownerID, "kept", []string{p1}, allOperations, nil)
	before := f.snapshot(t)
	// SR-351-0 c:5c8bd07c a create or revoke POST without exactly one Origin equal to the application origin gets 403.
	for label, change := range map[string]func(*http.Request){
		"no origin":      func(r *http.Request) { r.Header.Del("Origin") },
		"foreign origin": func(r *http.Request) { r.Header.Set("Origin", "https://attacker.test") },
		"two origins":    func(r *http.Request) { r.Header.Add("Origin", origin) },
		"null origin":    func(r *http.Request) { r.Header.Set("Origin", "null") },
	} {
		create := f.browser(http.MethodPost, settingsPath, session, url.Values{"token_name": {"forged"}}, change)
		expectStatus(t, create, http.StatusForbidden, "create "+label)
		if issuedValue.MatchString(create.Body.String()) {
			t.Fatal("forged create showed a token value")
		}
		expectStatus(t, f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {id}}, change), http.StatusForbidden, "revoke "+label)
	}
	if f.snapshot(t) != before {
		t.Fatal("a refused settings mutation changed the stored tokens")
	}
	// The same requests with the application origin are accepted.
	w, _ := f.settingsCreate(t, session, url.Values{"token_name": {"same origin"}})
	expectStatus(t, w, http.StatusOK, "same-origin create")
	expectStatus(t, f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {id}}, nil), http.StatusOK, "same-origin revoke")
}

// TestCase dadac429-935e-4e2b-831d-8a49f7912b66
func TestTokenSettingsRefusesProtectedAccount(t *testing.T) {
	f := openTokenFixture(t)
	_, id := f.seed(t, protectedID, "guarded-token-name", []string{p1}, allOperations, nil)
	session := f.signIn(t, "guarded")
	before := f.snapshot(t)
	// SR-349-0 c:d643fb8b a protected account gets 403 with a refusal message for the page, create and revoke, and no token list.
	page := f.browser(http.MethodGet, settingsPath, session, nil, nil)
	expectStatus(t, page, http.StatusForbidden, "protected settings page")
	for _, w := range []string{
		page.Body.String(),
		f.browser(http.MethodPost, settingsPath, session, url.Values{"token_name": {"x"}}, nil).Body.String(),
		f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {id}}, nil).Body.String(),
	} {
		if !strings.Contains(w, "protected") || strings.Contains(w, "guarded-token-name") || strings.Contains(w, "api-token-list") {
			t.Fatalf("protected refusal body %q", w)
		}
	}
	expectStatus(t, f.browser(http.MethodPost, settingsPath, session, url.Values{"token_name": {"x"}}, nil), http.StatusForbidden, "protected create")
	expectStatus(t, f.browser(http.MethodPost, revokePath, session, url.Values{"token_id": {id}}, nil), http.StatusForbidden, "protected revoke")
	if f.snapshot(t) != before {
		t.Fatal("a protected settings request changed the stored tokens")
	}
	// An unprotected owner sees the page.
	expectStatus(t, f.browser(http.MethodGet, settingsPath, f.signIn(t, "owner"), nil, nil), http.StatusOK, "owner settings page")
}
