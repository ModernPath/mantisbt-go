package web

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepg "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/projects"
)

func getIssueResponse(server *Server, segment, token string) (int, http.Header, string) {
	path := issueDetailPath + segment
	w := visit(server, http.MethodGet, path, "", token, func(r *http.Request) {
		r.RequestURI = path
	})
	return w.Code, w.Header(), w.Body.String()
}

func expectIssueResponse(t *testing.T, status int, headers http.Header, body string, expected int, expectedBody string) {
	t.Helper()
	if status != expected || body != expectedBody || headers.Get("Content-Type") != "application/json" ||
		headers.Get("Cache-Control") != "no-store" || headers.Get("Location") != "" {
		t.Errorf("issue response = (%d, %v, %q); want (%d, JSON no-store without redirect, %q)",
			status, headers, body, expected, expectedBody)
	}
}

func testIssueDetailExactRefusals(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	for _, segment := range []string{"broken", ".", "..", "%34" + newIssue[1:], newIssue} {
		t.Run(segment, func(t *testing.T) {
			status, headers, body := getIssueResponse(server, segment, "")
			expectIssueResponse(t, status, headers, body, 401, `{"error":"session_required"}`+"\n")
			status, headers, body = getIssueResponse(server, segment, session)
			expectIssueResponse(t, status, headers, body, 404, `{"error":"issue_unavailable"}`+"\n")
		})
	}
}

type recordingIssueDetail struct {
	calls atomic.Int32
	err   error
}

func (r *recordingIssueDetail) GetIssue(_ context.Context, _, _ string) (issues.Details, error) {
	r.calls.Add(1)
	return issues.Details{}, r.err
}

func testIssueDetailTransportAndRepositoryFailure(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	repo := &recordingIssueDetail{err: errors.New("private row diagnostics")}
	server.AttachIssueRead(repo)
	listener := httptest.NewTLSServer(server)
	t.Cleanup(listener.Close)
	client := listener.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	get := func(segment, token string, code int, body string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, listener.URL+issueDetailPath+segment, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = testAuthority
		if token != "" {
			request.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		value, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		expectIssueResponse(t, response.StatusCode, response.Header, string(value), code, body)
	}
	get(newIssue, "", 401, `{"error":"session_required"}`+"\n")
	for _, raw := range []string{".", "..", "%34" + newIssue[1:]} {
		get(raw, session, 404, `{"error":"issue_unavailable"}`+"\n")
	}
	if repo.calls.Load() != 0 {
		t.Fatalf("reader invoked %d times before authenticated canonical lookup", repo.calls.Load())
	}
	get(newIssue, session, 500, `{"error":"issue_read_failed"}`+"\n")
	if repo.calls.Load() != 1 {
		t.Fatalf("reader invoked %d times, want one", repo.calls.Load())
	}

	config := client.Transport.(*http.Transport).TLSClientConfig
	socket, err := tls.Dial("tcp", listener.Listener.Addr().String(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	if err := socket.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(socket, "GET %s%%ZZ HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", issueDetailPath, testAuthority); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(socket), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 400 || response.Header.Get("Content-Type") == "application/json" || repo.calls.Load() != 1 {
		t.Fatalf("invalid escape reached application: status %d, headers %v, reader calls %d", response.StatusCode, response.Header, repo.calls.Load())
	}
}

func seedReadIssue(t *testing.T, db *reportingDB, issueID, project, category, reporter, visibility, assignee, summary string) {
	t.Helper()
	db.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information,
		status, resolution, visibility, assignee_id) VALUES ($1,$2,$3,$4,$7,'description','steps','extra','new','open',$5,NULLIF($6,''));
		INSERT INTO issue_history (issue_id, actor_id, event_type) VALUES ($1,$4,'issue_created')`,
		issueID, project, category, reporter, visibility, assignee, summary)
}

func attachIssueDB(server *Server, db *reportingDB, policies projects.IssueReadPolicies) *issuepg.IssueReader {
	reader := issuepg.NewIssueReader(db.pool, policies, app.IssueProfiles{Identity: server.sessions})
	server.AttachIssueRead(issues.NewReading(reader))
	return reader
}

func decodeIssueResponse(t *testing.T, status int, headers http.Header, body string) issues.Details {
	t.Helper()
	if status != 200 || headers.Get("Content-Type") != "application/json" ||
		headers.Get("Cache-Control") != "no-store" || !strings.HasSuffix(body, "\n") {
		t.Fatalf("issue detail = (%d, %v, %.140q)", status, headers, body)
	}
	var detail issues.Details
	if err := json.Unmarshal([]byte(body), &detail); err != nil {
		t.Fatal(err)
	}
	return detail
}

func testIssueDetailDurableProjection(t *testing.T) {
	db, projects := projectDB(t)
	seedReadIssue(t, db, newIssue, pilotProject, disabledCategory, firstActor, "public", "", "Persisted summary")
	want := issues.Details{
		ID: newIssue, Project: issues.IssueProject{ID: pilotProject, Name: "Case intake"},
		Category: "Disabled category", Reporter: "reporter", Summary: strings.Repeat("ä", 128),
		Description: "\r\n" + strings.Repeat("ä", 65533), StepsToReproduce: strings.Repeat("å", 65533) + "\r\n",
		AdditionalInformation: strings.Repeat("ö", 32766) + "\r\n" + strings.Repeat("ö", 32767),
		Status:                "new", Resolution: "open", Visibility: "public", History: []issues.HistoryEvent{{Type: "issue_created", Actor: "reporter"}},
	}
	db.exec(t, `UPDATE issues SET summary=$1, description=$2, steps=$3, additional_information=$4 WHERE id=$5`,
		want.Summary, want.Description, want.StepsToReproduce, want.AdditionalInformation, newIssue)
	server, session, _ := verifyProjectSessions(t)
	attachIssueDB(server, db, projects)
	status, headers, body := getIssueResponse(server, newIssue, session)
	got := decodeIssueResponse(t, status, headers, body)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("authorized GET did not return the exact persisted fields and creation history")
	}
	status, headers, body = getIssueResponse(server, "%34"+newIssue[1:], session)
	expectIssueResponse(t, status, headers, body, 404, `{"error":"issue_unavailable"}`+"\n")
	db.exec(t, `DO $$ BEGIN
		IF (SELECT count(*) FROM issues) != 1 OR (SELECT count(*) FROM issue_history) != 1 OR
			(SELECT count(*) FROM issue_submission_receipts) != 0 THEN
			RAISE EXCEPTION 'read altered persisted issue state';
		END IF;
	END $$`)
}

// SR-327-0 refusal criterion 508c9e42-9271-599c-9e8e-030a56e1d137; TestCase b703f95b-e0c8-497e-8e57-26d8f51acf1a.
func TestIssueDetailRefusalContract(t *testing.T) {
	t.Run("exact_refusals", testIssueDetailExactRefusals)
	t.Run("transport", testIssueDetailTransportAndRepositoryFailure)
	t.Run("postgres_failure", testIssueReadProjectionFailures)
}

// SR-327-0 visibility criterion fa3709f5-4e38-5c67-ba2d-e51443a1f617; TestCase 0383fd0f-bd05-4c47-84ca-e29c78f6ba4c.
func TestIssueDetailPolicyAndProjection(t *testing.T) {
	t.Run("durable_projection", testIssueDetailDurableProjection)
	t.Run("snapshot", testIssueDetailReadSnapshot)
	t.Run("project_and_private_gates", testIssueReadProjectAndPrivateGates)
	t.Run("shared_visibility_boundary", testIssuePolicySharedReadBoundary)
}
