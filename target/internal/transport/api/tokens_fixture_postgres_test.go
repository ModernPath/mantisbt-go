package api_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	identitystore "mantisbtmodern.local/pilot/internal/identity/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/transport/api"
	"mantisbtmodern.local/pilot/internal/transport/web"
)

const (
	authority    = "pilot.test:8443"
	origin       = "https://" + authority
	password     = "disposable token fixture password"
	settingsPath = "/workspace/account/api-tokens"
	revokePath   = "/workspace/account/api-tokens/revoke"
	nativeCreate = "/api/v1/users/me/token"

	ownerID     = "actor-owner"
	otherID     = "actor-other"
	protectedID = "actor-protected"
	disabledID  = "actor-disabled"
	longID      = "actor-long"

	// P1 and P2 are private projects the owner is a member of; P3 is private
	// without the owner; P4 is disabled.
	p1 = "a1000000-0000-4000-8000-000000000001"
	p2 = "a2000000-0000-4000-8000-000000000002"
	p3 = "a3000000-0000-4000-8000-000000000003"
	p4 = "a4000000-0000-4000-8000-000000000004"
)

var (
	longUsername = strings.Repeat("l", 110)
	verifier     = sync.OnceValues(func() ([]byte, error) { return bcrypt.GenerateFromPassword([]byte(password), 12) })
	issuedValue  = regexp.MustCompile(`id="api-token-value">([A-Za-z0-9_-]{43})<`)
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

type tokenFixture struct {
	admin    *pgx.Conn
	schema   string
	role     string
	pool     *pgxpool.Pool
	clock    *clock
	sessions *identity.Service
	tokens   *identity.TokenService
	api      *api.Server
	scope    app.TokenScope
	handler  http.Handler
	web      *web.Server
}

func openTokenFixture(t *testing.T) *tokenFixture {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("set MANTIS_PILOT_PG_DSN to an isolated PostgreSQL 16 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	switch cfg.ConnConfig.Host {
	case "127.0.0.1", "localhost", "::1":
	default:
		t.Fatal("PostgreSQL fixture must be on loopback")
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	f := &tokenFixture{admin: admin, schema: fmt.Sprintf("tokens_%x", suffix), role: fmt.Sprintf("tokens_app_%x", suffix)}
	f.exec(t, "CREATE ROLE "+f.role+" NOLOGIN")
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP ROLE "+f.role) })
	f.exec(t, "CREATE SCHEMA "+f.schema)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+f.schema+" CASCADE") })
	f.exec(t, "SET search_path TO "+f.schema)
	files, err := filepath.Glob("../../../migrations/00*.sql")
	if err != nil || len(files) == 0 {
		t.Fatal("packaged migrations not found")
	}
	sort.Strings(files)
	for _, file := range files {
		migration, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		f.exec(t, string(migration))
	}
	// The documented runtime grants (target/README.md) for the token store.
	f.exec(t, "GRANT USAGE ON SCHEMA "+f.schema+" TO "+f.role)
	f.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+f.schema+" TO "+f.role)
	f.exec(t, "GRANT INSERT, DELETE, UPDATE (last_used_at) ON api_tokens TO "+f.role)
	f.exec(t, `INSERT INTO projects (id, name, enabled, is_public) VALUES
		('`+p1+`', 'Alpha', true, false), ('`+p2+`', 'Beta', true, false),
		('`+p3+`', 'Gamma', true, false), ('`+p4+`', 'Delta', false, false)`)
	f.exec(t, `INSERT INTO project_members (project_id, actor_id) VALUES
		('`+p1+`', '`+ownerID+`'), ('`+p2+`', '`+ownerID+`'), ('`+p4+`', '`+ownerID+`'),
		('`+p1+`', '`+protectedID+`'), ('`+p1+`', '`+disabledID+`'), ('`+p1+`', '`+longID+`')`)
	cfg.ConnConfig.RuntimeParams["search_path"] = f.schema
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+f.role)
		return err
	}
	f.pool, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.pool.Close)

	hash, err := verifier()
	if err != nil {
		t.Fatal(err)
	}
	f.clock = &clock{now: time.Date(2027, 1, 15, 10, 30, 0, 0, time.UTC)}
	f.sessions, err = identity.New([]identity.Account{
		{ID: ownerID, Username: "owner", DisplayName: "Token Owner", Verifier: string(hash), Enabled: true},
		{ID: otherID, Username: "other", Verifier: string(hash), Enabled: true},
		{ID: protectedID, Username: "guarded", Verifier: string(hash), Enabled: true, Protected: true},
		{ID: disabledID, Username: "disabled", Verifier: string(hash)},
		{ID: longID, Username: longUsername, Verifier: string(hash), Enabled: true},
	}, f.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	reader := projectstore.New(f.pool)
	f.tokens = identity.NewTokenService(f.sessions, identitystore.NewTokenStore(f.pool), app.TokenProjects{Reader: reader}, rand.Reader)
	f.scope = app.TokenScope{Projects: reader}
	f.web = web.New(f.sessions, authority, origin)
	f.web.AttachProjects(reader)
	f.web.AttachAPITokens(f.tokens)
	f.mount(api.Options{})
	return f
}

// mount rebuilds the native server with the account profiles and options,
// as a restart with another configuration would (Epic 967).
func (f *tokenFixture) mount(options api.Options) {
	if options.Profiles == nil {
		options.Profiles = f.sessions
	}
	f.api = api.New(f.tokens, f.scope, authority, options)
	f.handler = api.Mount(f.web, f.api)
}

func (f *tokenFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if len(args) == 0 {
		args = []any{pgx.QueryExecModeSimpleProtocol}
	}
	if _, err := f.admin.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (f *tokenFixture) signIn(t *testing.T, username string) string {
	t.Helper()
	session, accepted, err := f.sessions.Begin(username, password, "")
	if err != nil || !accepted {
		t.Fatalf("could not sign in %s", username)
	}
	return session
}

// seed stores a token directly, as an earlier create would have.
func (f *tokenFixture) seed(t *testing.T, owner, name string, projects []string, operations []string, expires *time.Time) (string, string) {
	t.Helper()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		t.Fatal(err)
	}
	value := base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(value))
	var id string
	err := f.admin.QueryRow(context.Background(), `INSERT INTO `+f.schema+`.api_tokens
		(id, owner_id, name, digest, project_ids, operations, expires_at, created_at)
		VALUES (gen_random_uuid(), $1, $2, $3, $4::uuid[], $5::text[], $6, $7) RETURNING id::text`,
		owner, name, digest[:], projects, operations, expires, f.clock.Now().Add(-time.Hour)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return value, id
}

type storedToken struct {
	ID         string     `json:"id"`
	Owner      string     `json:"owner"`
	Name       string     `json:"name"`
	Digest     string     `json:"digest"`
	Projects   []string   `json:"projects"`
	Operations []string   `json:"operations"`
	ExpiresAt  *time.Time `json:"expires_at"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

func (f *tokenFixture) rows(t *testing.T) []storedToken {
	t.Helper()
	var raw string
	err := f.admin.QueryRow(context.Background(), `SELECT COALESCE(json_agg(json_build_object(
		'id', id, 'owner', owner_id, 'name', name, 'digest', encode(digest, 'hex'),
		'projects', (SELECT array_agg(p::text ORDER BY p::text) FROM unnest(project_ids) p),
		'operations', (SELECT array_agg(o ORDER BY o) FROM unnest(operations) o),
		'expires_at', expires_at, 'created_at', created_at, 'last_used_at', last_used_at)
		ORDER BY owner_id, name), '[]')::text FROM `+f.schema+`.api_tokens`).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var rows []storedToken
	if err := json.Unmarshal([]byte(raw), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// snapshot is the stored tokens apart from last use, which every
// authenticated native request records.
func (f *tokenFixture) snapshot(t *testing.T) string {
	t.Helper()
	rows := f.rows(t)
	for i := range rows {
		rows[i].LastUsedAt = nil
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// fullSnapshot is every stored token column, including last use.
func (f *tokenFixture) fullSnapshot(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(f.rows(t))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func (f *tokenFixture) row(t *testing.T, id string) (storedToken, bool) {
	t.Helper()
	for _, row := range f.rows(t) {
		if row.ID == id {
			return row, true
		}
	}
	return storedToken{}, false
}

// token is the stored token as Identity returns it to the scope check.
func (f *tokenFixture) token(t *testing.T, id string) identity.Token {
	t.Helper()
	row, ok := f.row(t, id)
	if !ok {
		t.Fatalf("no stored token %s", id)
	}
	token := identity.Token{ID: row.ID, OwnerID: row.Owner, Name: row.Name, ExpiresAt: row.ExpiresAt, CreatedAt: row.CreatedAt, LastUsedAt: row.LastUsedAt}
	token.Scope.Projects = row.Projects
	for _, operation := range row.Operations {
		token.Scope.Operations = append(token.Scope.Operations, identity.Operation(operation))
	}
	return token
}

func (f *tokenFixture) rowNamed(t *testing.T, owner, name string) storedToken {
	t.Helper()
	for _, row := range f.rows(t) {
		if row.Owner == owner && row.Name == name {
			return row
		}
	}
	t.Fatalf("no stored token %q for %s", name, owner)
	return storedToken{}
}

// native sends a request to the native API with an optional Authorization header.
func (f *tokenFixture) native(method, path, authorization, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *tokenFixture) bearer(method, path, value, body string) *httptest.ResponseRecorder {
	return f.native(method, path, "Bearer "+value, body, nil)
}

// browser sends a settings-page request with the session cookie and, for a
// POST, the form media type and the application origin.
func (f *tokenFixture) browser(method, path, session string, form url.Values, change func(*http.Request)) *httptest.ResponseRecorder {
	body := ""
	if form != nil {
		body = form.Encode()
	}
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
	}
	if session != "" {
		r.AddCookie(&http.Cookie{Name: "__Host-mantis_session", Value: session})
	}
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f *tokenFixture) settingsCreate(t *testing.T, session string, form url.Values) (*httptest.ResponseRecorder, string) {
	t.Helper()
	w := f.browser(http.MethodPost, settingsPath, session, form, nil)
	value := ""
	if match := issuedValue.FindStringSubmatch(w.Body.String()); match != nil {
		value = match[1]
	}
	return w, value
}

type createdToken struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
	Scope struct {
		Projects   []string `json:"projects"`
		Operations []string `json:"operations"`
	} `json:"scope"`
	ExpiresAt *time.Time `json:"expires_at"`
	User      struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"user"`
}

func decodeCreated(t *testing.T, w *httptest.ResponseRecorder) createdToken {
	t.Helper()
	if w.Code != http.StatusCreated {
		t.Fatalf("create returned %d %q; want 201", w.Code, w.Body.String())
	}
	var created createdToken
	decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&created); err != nil {
		t.Fatalf("create response %q: %v", w.Body.String(), err)
	}
	return created
}

func digestOf(value string) string {
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", digest[:])
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, status int, label string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("%s: status %d %q; want %d", label, w.Code, w.Body.String(), status)
	}
}

func expectInsufficientScope(t *testing.T, w *httptest.ResponseRecorder, label string) {
	t.Helper()
	expectStatus(t, w, http.StatusForbidden, label)
	if got := w.Header().Get("WWW-Authenticate"); got != `Bearer error="insufficient_scope"` {
		t.Fatalf("%s: WWW-Authenticate %q; want insufficient_scope", label, got)
	}
}

func sameSet(got, want []string) bool {
	got, want = slices.Clone(got), slices.Clone(want)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

func ptr(t time.Time) *time.Time { return &t }
