package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

const attachmentTestID = "5128b966-d440-45ac-8d20-56347abd4661"

func attachmentTestRoute(issueID, attachmentID string) string {
	return issueDetailPath + issueID + "/attachments/" + attachmentID + "/content"
}

type attachmentTestReader func(ctx context.Context, actor, issueID, attachmentID string) (issues.AttachmentContent, error)

func (read attachmentTestReader) ReadAttachment(ctx context.Context, actor, issueID, attachmentID string) (issues.AttachmentContent, error) {
	return read(ctx, actor, issueID, attachmentID)
}

// SR-337 criterion 03bc764e-2eed-5f5f-b6d9-fe28de0bd5a1; TestCase 14ee438e-0d92-4655-9ffc-9d2f4c686dbb.
func TestAttachmentContentHTTPResponses(t *testing.T) {
	server, session, _ := verifyProjectSessions(t)
	route := attachmentTestRoute(newIssue, attachmentTestID)
	t.Run("request-boundary", func(t *testing.T) {
		server.AttachAttachmentReader(attachmentTestReader(func(context.Context, string, string, string) (issues.AttachmentContent, error) {
			t.Fatal("an ineligible request reached the attachment reader")
			return issues.AttachmentContent{}, nil
		}))
		for _, tc := range []struct {
			name, method, route, token string
			alter                      func(*http.Request)
			status                     int
			body, allow                string
		}{
			{"missing session", http.MethodGet, route, "", nil, 401, "{\"error\":\"session_required\"}\n", ""},
			{"invalid session", http.MethodGet, route, "unknown", nil, 401, "{\"error\":\"session_required\"}\n", ""},
			{"session before method", http.MethodPost, route, "", nil, 401, "{\"error\":\"session_required\"}\n", ""},
			{"method before UUID", http.MethodHead, attachmentTestRoute("bad", attachmentTestID), session, nil, 405, "Method not allowed.\n", "GET"},
			{"malformed issue UUID", http.MethodGet, attachmentTestRoute("bad", attachmentTestID), session, nil, 404, "{\"error\":\"attachment_unavailable\"}\n", ""},
			{"uppercase file UUID", http.MethodGet, attachmentTestRoute(newIssue, "5128B966-d440-45ac-8d20-56347abd4661"), session, nil, 404, "{\"error\":\"attachment_unavailable\"}\n", ""},
			{"escaped file UUID", http.MethodGet, attachmentTestRoute(newIssue, "%35"+attachmentTestID[1:]), session, nil, 404, "{\"error\":\"attachment_unavailable\"}\n", ""},
			{"unauthenticated malformed file UUID", http.MethodGet, attachmentTestRoute(newIssue, "bad"), "", nil, 401, "{\"error\":\"session_required\"}\n", ""},
			{"bare removal path cannot download", http.MethodGet, issueDetailPath + newIssue + "/attachments/" + attachmentTestID, session, nil, 405, "Method not allowed.\n", "DELETE"},
			{"trailing slash", http.MethodGet, route + "/", session, nil, 404, "404 page not found\n", ""},
			{"escaped route component", http.MethodGet, issueDetailPath + newIssue + "/%61ttachments/" + attachmentTestID + "/content", session, nil, 404, "404 page not found\n", ""},
			{"wrong authority", http.MethodGet, route, session, func(r *http.Request) { r.Host = "elsewhere.test:8443" }, 400, "Invalid request authority.\n", ""},
			{"without TLS", http.MethodGet, route, session, func(r *http.Request) { r.TLS = nil }, 400, "Invalid request authority.\n", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				response := visit(server, tc.method, tc.route, "", tc.token, func(r *http.Request) {
					r.RequestURI = tc.route
					if tc.alter != nil {
						tc.alter(r)
					}
				})
				if response.Code != tc.status || response.Body.String() != tc.body || response.Header().Get("Allow") != tc.allow {
					t.Fatalf("response = %d %q, Allow %q, want %d %q, Allow %q", response.Code, response.Body.String(), response.Header().Get("Allow"), tc.status, tc.body, tc.allow)
				}
				assertAttachmentRefusalHeaders(t, response.Header())
			})
		}
	})

	t.Run("read-failure", func(t *testing.T) {
		for _, tc := range []struct {
			readerErr error
			status    int
			code      string
		}{
			{fmt.Errorf("private lookup detail: %w", issues.ErrAttachmentUnavailable), 404, "attachment_unavailable"},
			{errors.New("private storage diagnostics"), 500, "attachment_read_failed"},
		} {
			server.AttachAttachmentReader(attachmentTestReader(func(context.Context, string, string, string) (issues.AttachmentContent, error) {
				return issues.AttachmentContent{Filename: "private.txt", MediaType: "text/plain", Bytes: []byte("private data")}, tc.readerErr
			}))
			response := visit(server, http.MethodGet, route, "", session, func(r *http.Request) {
				r.RequestURI = route
			})
			expectIssueResponse(t, response.Code, response.Header(), response.Body.String(), tc.status, fmt.Sprintf("{\"error\":%q}\n", tc.code))
			assertAttachmentRefusalHeaders(t, response.Header())
		}
	})

	t.Run("secure-download", func(t *testing.T) {
		body := []byte{0, '\n', '\r', 0xff, 'a', 0}
		for _, tc := range []struct{ filename, mediaType, wantName, wantType string }{
			{"/var/files/résumé.pdf", "application/pdf", "résumé.pdf", "application/pdf"},
			{"C:\\private\\../unsafe\r\n\u202e.txt", "text/plain\r\nX-Leak: true", "unsafe.txt", "application/octet-stream"},
			{"../..", "", "attachment", "application/octet-stream"},
		} {
			server.AttachAttachmentReader(attachmentTestReader(func(_ context.Context, actor, issueID, attachmentID string) (issues.AttachmentContent, error) {
				if actor != firstActor || issueID != newIssue || attachmentID != attachmentTestID {
					t.Errorf("reader lookup = (%q, %q, %q)", actor, issueID, attachmentID)
				}
				return issues.AttachmentContent{Filename: tc.filename, MediaType: tc.mediaType, Bytes: body}, nil
			}))
			listener := httptest.NewTLSServer(server)
			request, err := http.NewRequest(http.MethodGet, listener.URL+route+"?actor=untrusted", nil)
			if err != nil {
				listener.Close()
				t.Fatal(err)
			}
			request.Host = testAuthority
			request.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
			request.Header.Set("Range", "bytes=0-1")
			response, err := listener.Client().Do(request)
			if err != nil {
				listener.Close()
				t.Fatal(err)
			}
			gotBody, readErr := io.ReadAll(response.Body)
			response.Body.Close()
			listener.Close()
			disposition, params, mimeErr := mime.ParseMediaType(response.Header.Get("Content-Disposition"))
			if response.StatusCode != 200 || readErr != nil || !bytes.Equal(gotBody, body) || disposition != "attachment" || mimeErr != nil || params["filename"] != tc.wantName ||
				response.Header.Get("Content-Type") != tc.wantType || response.Header.Get("Content-Length") != strconv.Itoa(len(body)) ||
				response.Header.Get("Cache-Control") != "no-store" || response.Header.Get("X-Content-Type-Options") != "nosniff" ||
				response.Header.Get("Content-Range") != "" || response.Header.Get("X-Leak") != "" {
				t.Fatalf("download = %d %v %v (read %v, parse %v), want secured attachment %q with exact bytes", response.StatusCode, response.Header, gotBody, readErr, mimeErr, tc.wantName)
			}
		}
	})
}

func assertAttachmentRefusalHeaders(t *testing.T, headers http.Header) {
	t.Helper()
	if headers.Get("Cache-Control") != "no-store" {
		t.Errorf("refusal has unsafe cache policy: %v", headers)
	}
	for _, header := range []string{"Content-Disposition", "Content-Length", "Content-Range", "Location"} {
		if value := headers.Get(header); value != "" {
			t.Errorf("refusal set %s %q", header, value)
		}
	}
}
