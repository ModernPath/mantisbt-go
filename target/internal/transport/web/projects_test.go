package web

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/projects"
)

const chooserPath = "/workspace/projects"
const optionsPrefix = "/workspace/api/projects/"

func TestProjectChooserRoutes(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	reader := &countingProjects{}
	server.AttachProjects(reader)
	server.AttachReportOptions(reader)
	for _, test := range []struct {
		path, token, body, location string
		status                      int
	}{
		{chooserPath, "", "Session required.\n", "", 401},
		{chooserPath + "/select", "", "Session required.\n", "", 401},
		{chooserPath + "/select", session, "Project unavailable.\n", "", 404},
		{chooserPath + "/./select", session, "Project unavailable.\n", "", 404},
		{chooserPath + "/%31" + pilotProject[1:] + "/select", session, "Project unavailable.\n", "", 404},
		{"/workspace?project=%ZZ", session, "Project unavailable.\n", "", 404},
		{"/workspace?project=" + pilotProject + "&project=%ZZ", session, "Project unavailable.\n", "", 404},
		{"/workspace?project=%ZZ&%ZZ=x", session, "Invalid workspace query.\n", "", 400},
		{"/workspace?%ZZ=x&project=%ZZ", session, "Invalid workspace query.\n", "", 400},
		{"/workspace?%ZZ=x", session, "Invalid workspace query.\n", "", 400},
		{"/workspace?ignored=%ZZ", session, "", "", 200},
		{"/workspace?%ZZ=x", "", "", signInPath, 303},
	} {
		t.Run(test.path+"/"+http.StatusText(test.status), func(t *testing.T) {
			got := visit(server, http.MethodGet, test.path, "", test.token, nil)
			expectResponse(t, got, test.status, test.location)
			if test.body != "" && got.Body.String() != test.body {
				t.Fatalf("body = %q, want %q", got.Body.String(), test.body)
			}
			if got.Header().Get("Set-Cookie") != "" {
				t.Fatal("chooser changed a cookie")
			}
		})
	}
	if reader.calls != 0 {
		t.Fatalf("invalid requests caused %d Projects calls", reader.calls)
	}
}

func TestReportOptionsRoute(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	reader := &countingProjects{}
	server.AttachProjects(reader)
	server.AttachReportOptions(reader)
	for _, path := range []string{optionsPrefix + "report-options", optionsPrefix + "/report-options", optionsPrefix + "./report-options", optionsPrefix + "%31" + pilotProject[1:] + "/report-options"} {
		for _, test := range []struct {
			token, body string
			status      int
		}{
			{"", "{\"error\":\"session_required\"}\n", 401},
			{session, "{\"error\":\"project_unavailable\"}\n", 404},
		} {
			t.Run(path+"/"+http.StatusText(test.status), func(t *testing.T) {
				got := visit(server, http.MethodGet, path, "", test.token, nil)
				expectResponse(t, got, test.status, "")
				if got.Body.String() != test.body || !strings.HasPrefix(got.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("options returned %q with content type %q", got.Body.String(), got.Header().Get("Content-Type"))
				}
			})
		}
	}
	if reader.calls != 0 {
		t.Fatalf("invalid requests caused %d Projects calls", reader.calls)
	}
}

type countingProjects struct{ calls int }

func (r *countingProjects) List(context.Context, string) ([]projects.Project, error) {
	r.calls++
	return nil, projects.ErrUnavailable
}
func (r *countingProjects) Lookup(context.Context, string, string) (projects.Project, error) {
	r.calls++
	return projects.Project{}, projects.ErrUnavailable
}
func (r *countingProjects) ReportOptions(context.Context, string, string) (projects.ReportOptions, error) {
	r.calls++
	return projects.ReportOptions{}, projects.ErrUnavailable
}

func TestProjectRawHTTPRoutes(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	reader := &countingProjects{}
	server.AttachProjects(reader)
	server.AttachReportOptions(reader)
	listener := httptest.NewTLSServer(server)
	defer listener.Close()
	for _, tc := range []struct {
		path, token, body string
		status            int
	}{
		{chooserPath + "/%ZZ/select", session, "400 Bad Request", 400},
		{chooserPath + "/%2e/select", session, "Project unavailable.\n", 404},
		{chooserPath + "/../select", session, "Project unavailable.\n", 404},
		{chooserPath + "/../select", "", "Session required.\n", 401},
		{chooserPath + "/select", session, "Project unavailable.\n", 404},
		{chooserPath + "/select", "", "Session required.\n", 401},
		{workspacePath + "?project=%ZZ", session, "Project unavailable.\n", 404},
		{workspacePath + "?project=" + pilotProject + "&project=%ZZ", session, "Project unavailable.\n", 404},
		{workspacePath + "?%ZZ=x", session, "Invalid workspace query.\n", 400},
		{workspacePath + "?project=%ZZ&%ZZ=x", session, "Invalid workspace query.\n", 400},
		{workspacePath + "?%ZZ=x&project=%ZZ", session, "Invalid workspace query.\n", 400},
		{workspacePath + "?project=" + pilotProject + "&%ZZ=x", session, "Invalid workspace query.\n", 400},
		{workspacePath + "?%ZZ=x&project=" + pilotProject + "&project=" + publicProject, session, "Invalid workspace query.\n", 400},

		{optionsPrefix + "/report-options", session, "{\"error\":\"project_unavailable\"}\n", 404},
		{optionsPrefix + "report-options", "", "{\"error\":\"session_required\"}\n", 401},
	} {
		t.Run(tc.path+"/"+http.StatusText(tc.status), func(t *testing.T) {
			tlsConfig := listener.Client().Transport.(*http.Transport).TLSClientConfig
			conn, err := tls.Dial("tcp", listener.Listener.Addr().String(), tlsConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nCookie: %s=%s\r\nConnection: close\r\n\r\n", tc.path, testAuthority, sessionCookie, tc.token)
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != tc.status || string(body) != tc.body || response.Header.Get("Location") != "" {
				t.Fatalf("raw HTTP returned %d %q and error %v", response.StatusCode, body, err)
			}
		})
	}
	if reader.calls != 0 {
		t.Fatalf("invalid raw requests caused %d Projects calls", reader.calls)
	}
}
