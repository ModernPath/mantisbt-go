package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

func filterNavigation(r *http.Request) {
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
}

// Target criterion 35dc1b83-3b1e-52ea-9dc7-8a70979c8e1d and TestCase
// 4a690837-3eab-4b67-961f-70040ceee8cf exercise the HTTP refusal before any issue read.
func TestWorkspaceFilterHTTPBoundary(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	if err := server.AttachCompatibilityFilters(reporting.FilterConfig{PageSize: 20}, nil, nil); err != nil {
		t.Fatal(err)
	}
	got := visit(server, http.MethodGet, "/workspace/search?search=Quartz", "", session, filterNavigation)
	location, err := url.Parse(got.Header().Get("Location"))
	if err != nil || got.Code != 303 || location.Path != workspacePath ||
		location.Query().Get("view") != "temporary" || !signatureValue(location.Query().Get("filter")) {
		t.Fatalf("temporary redirect = %d, %q, %v", got.Code, got.Header().Get("Location"), err)
	}
	reader := &queueFixture{}
	server.AttachQueue(reader)
	for _, example := range []struct {
		url     string
		code    int
		message string
	}{
		{"/workspace?q=%FF&page=0", 400, "Invalid issue filter.\n"},
		{"/workspace?q=%00", 400, "Invalid issue filter.\n"},
		{"/workspace?q=%zz", 400, "Invalid issue filter.\n"},
		{"/workspace?q=one&q=two", 400, "Invalid issue filter.\n"},
		{"/workspace?status=new&status=resolved", 400, "Invalid issue filter.\n"},
		{"/workspace?status=unknown", 400, "Invalid issue filter.\n"},
		{"/workspace?q=" + strings.Repeat("%E2%80%83", 129), 400, "Invalid issue filter.\n"},
		{"/workspace?project=bad&q=%FF", 404, "Project unavailable.\n"},
		{"/workspace?%ZZ=1&q=%FF", 400, "Invalid workspace query.\n"},
		{"/workspace?ignored=%ZZ", 200, ""},
		{"/workspace?q=%E2%80%83&status=", 200, ""},
		{"/workspace?view=working&q=", 400, "Invalid issue filter.\n"},
		{"/workspace/search?search=Quartz", 403, "Request origin not allowed.\n"},
	} {
		reader.last = reporting.Request{}
		got := visit(server, http.MethodGet, example.url, "", session, nil)
		if got.Code != example.code || (example.message != "" && got.Body.String() != example.message) {
			t.Fatalf("%s returned %d %q", example.url, got.Code, got.Body.String())
		}
		if example.code != 200 && reader.last.Actor != "" {
			t.Fatalf("%s read the queue before refusal", example.url)
		}
		if example.code == 200 && (reader.last.Actor == "" || reader.last.Search != "" || reader.last.Status != "") {
			t.Fatalf("%s did not resolve unfiltered defaults", example.url)
		}
	}
	oversized := searchFilterPath + "?search=" + strings.Repeat("x", maxFormBytes)
	refusedOrigin := visit(server, http.MethodGet, oversized, "", session, nil)
	if refusedOrigin.Code != 403 || refusedOrigin.Body.String() != "Request origin not allowed.\n" {
		t.Fatalf("oversized search origin refusal = %d %q", refusedOrigin.Code, refusedOrigin.Body.String())
	}
	refusedSize := visit(server, http.MethodGet, oversized, "", session, filterNavigation)
	if refusedSize.Code != 400 || refusedSize.Body.String() != "Invalid issue filter.\n" {
		t.Fatalf("oversized search after origin check = %d %q", refusedSize.Code, refusedSize.Body.String())
	}
	signedOut := visit(server, http.MethodGet, "/workspace?%ZZ=1&q=%FF", "", "", nil)
	expectResponse(t, signedOut, 303, signInPath)
}
