package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// serveJobsArtifact starts the built artifact on the HTTPS listener with the
// runtime database and returns its address and a client that trusts it.
func serveJobsArtifact(t *testing.T, a startupArtifact, dsn, schema string) (string, *http.Client) {
	t.Helper()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reserved.Addr().String()
	reserved.Close()
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, a.binary, "-listen", address, "-authority", address, "-accounts", a.accounts, "-tls-cert", a.cert, "-tls-key", a.key)
	command.Env = append(os.Environ(), "MANTIS_PILOT_DATABASE_URL="+dsn, "MANTIS_APPLICATION_SCHEMA="+schema)
	var log bytes.Buffer
	command.Stdout, command.Stderr = &log, &log
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = command.Wait()
	})
	certificate, err := os.ReadFile(a.cert)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(certificate)
	client := &http.Client{Timeout: 5 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(client.CloseIdleConnections)
	deadline := time.Now().Add(15 * time.Second)
	for {
		response, err := client.Get("https://" + address + "/workspace/sign-in")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return address, client
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("artifact did not listen: %v: %s", err, log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestCase 149c7df8-3c67-40ab-886b-55f3e79ee79e
// SR-385 c:45f7531e no HTTP request runs a job: GET and POST requests to
// /jobs, /api/v1/jobs and /workspace/admin/jobs on the application's HTTPS
// listener, without credentials, with a valid signed-in session and with a
// valid Bearer token, get no 2xx answer and run no job.
func TestJobsHaveNoHTTPRoute(t *testing.T) {
	f := newJobsFixture(t)
	artifact := buildStartupArtifact(t)
	// A project the fixture account belongs to, and an API token of that account.
	const project = "c9730000-0000-4000-8000-000000000973"
	const tokenValue = "epic973-jobs-route-probe-token-value-000000"
	digest := sha256.Sum256([]byte(tokenValue))
	f.exec(t, `INSERT INTO `+f.schema+`.projects (id, name, enabled, is_public) VALUES ('`+project+`', 'Jobs probe', true, false);
		INSERT INTO `+f.schema+`.project_members (project_id, actor_id) VALUES ('`+project+`', 'fixture-pilot')`)
	if _, err := f.admin.Exec(t.Context(), `INSERT INTO `+f.schema+`.api_tokens (id, owner_id, name, digest, project_ids, operations, created_at)
		VALUES (gen_random_uuid(), 'fixture-pilot', 'jobs probe', $1, ARRAY['`+project+`']::uuid[], ARRAY['issue-read'], now())`, digest[:]); err != nil {
		t.Fatal(err)
	}
	address, client := serveJobsArtifact(t, artifact, f.dsn, f.schema)
	origin := "https://" + address
	request := func(method, path string, header http.Header, body string) int {
		t.Helper()
		r, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, values := range header {
			r.Header[name] = values
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return response.StatusCode
	}
	// A valid signed-in session.
	form := url.Values{"username": {"pilot"}, "password": {"epic-969-fixture-only"}}.Encode()
	r, _ := http.NewRequest(http.MethodPost, origin+"/workspace/sign-in", strings.NewReader(form))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	var session string
	for _, cookie := range response.Cookies() {
		if cookie.Name == sessionCookieName {
			session = cookie.Value
		}
	}
	sessionHeader := http.Header{"Cookie": {sessionCookieName + "=" + session}, "Origin": {origin}}
	bearerHeader := http.Header{"Authorization": {"Bearer " + tokenValue}}
	if session == "" || request(http.MethodGet, "/workspace", sessionHeader, "") != http.StatusOK {
		t.Fatalf("the fixture session is not valid (sign-in status %d)", response.StatusCode)
	}
	if status := request(http.MethodGet, "/api/v1/users/me", bearerHeader, ""); status != http.StatusOK {
		t.Fatalf("the fixture Bearer token is not valid: status %d", status)
	}
	for _, path := range []string{"/jobs", "/api/v1/jobs", "/workspace/admin/jobs"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for name, header := range map[string]http.Header{"no credentials": {}, "session": sessionHeader, "bearer": bearerHeader} {
				// SR-385 c:45f7531e no 2xx answer.
				if status := request(method, path, header, "job=run-due"); status >= 200 && status < 300 {
					t.Errorf("%s %s with %s: status %d", method, path, name, status)
				}
			}
		}
	}
	// SR-385 c:45f7531e no job ran: no lease was taken and no attempt recorded.
	if leases, runs := f.count(t, "scheduled_job_leases"), f.count(t, "scheduled_job_runs"); leases != 0 || runs != 0 {
		t.Fatalf("%d leases and %d runs after the requests", leases, runs)
	}
}
