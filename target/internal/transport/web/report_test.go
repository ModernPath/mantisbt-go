package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/issues"
)

const (
	pilotProject  = "11111111-1111-4111-8111-111111111111"
	pilotCategory = "22222222-2222-4222-8222-222222222222"
	badCategory   = "33333333-3333-4333-8333-333333333333"
	newIssue      = "44444444-4444-4444-8444-444444444444"
)

type reportingFixture struct{ available bool }

func (f *reportingFixture) ReportProject(_ context.Context, actor, projectID string) (issues.Project, error) {
	if !f.available || projectID != pilotProject || actor != "actor-fixture-1" {
		return issues.Project{}, issues.ErrProjectUnavailable
	}
	return issues.Project{
		ID: pilotProject, Name: "Pilot project",
		Initial: issues.InitialState{Status: "new", Resolution: "open", Visibility: "public"},
		Categories: []issues.Category{
			{ID: pilotCategory, Name: "Eligible", ProjectID: pilotProject, Enabled: true},
			{ID: badCategory, Name: "Configured handler", ProjectID: pilotProject, DefaultHandler: "fixture-handler", Enabled: true},
		},
	}, nil
}

type recordingReportStore struct {
	calls   int
	report  issues.Report
	initial issues.InitialState
	err     error
}

func (f *recordingReportStore) SaveReport(_ context.Context, _, _ string, report issues.Report, initial issues.InitialState) (string, error) {
	f.calls++
	f.report = report
	f.initial = initial
	return newIssue, f.err
}

func reportFixture(t *testing.T) (*Server, string, *reportingFixture, *recordingReportStore) {
	t.Helper()
	server, sessions := fixtureServer(t)
	token, accepted, err := sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize a verified fixture session")
	}
	projects, store := &reportingFixture{available: true}, &recordingReportStore{}
	if err := server.AttachReporting(issues.NewReporting(projects, store)); err != nil {
		t.Fatal(err)
	}
	return server, token, projects, store
}

func getReportForm(t *testing.T, server *Server, session string) (url.Values, string) {
	t.Helper()
	return getProjectReportForm(t, server, session, pilotProject, pilotCategory)
}

func getProjectReportForm(t *testing.T, server *Server, session, project, category string) (url.Values, string) {
	t.Helper()
	page := visit(server, http.MethodGet, "/workspace/issues/new?project="+project, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	body := page.Body.String()
	input := url.Values{
		"project": {project}, "category": {category},
		"summary": {"Pilot issue"}, "description": {"Example\r\nmultiline"},
	}
	for _, name := range []string{"form_token", "submission_key"} {
		field := regexp.MustCompile(`name="` + name + `" value="([^"]+)"`).FindStringSubmatch(body)
		if len(field) != 2 {
			t.Fatal("report page did not issue both scoped form values")
		}
		input.Set(name, html.UnescapeString(field[1]))
	}
	return input, body
}

// UR-265-0 criterion 17fbc1e1-7b2e-405b-99b8-53ec8886cf79; TestCase b2ea4bd5-9570-4a2d-bf36-a2376c87abb5.
func TestReportFormRoute(t *testing.T) {
	server, session, _, store := reportFixture(t)
	input, body := getReportForm(t, server, session)
	if !strings.Contains(body, pilotCategory) || strings.Contains(body, badCategory) || strings.Contains(body, "Configured handler") {
		t.Fatal("form's category choices differ from eligibility")
	}
	input.Set("category", badCategory)
	refused := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), session, nil)
	expectResponse(t, refused, http.StatusUnprocessableEntity, "")
	if !strings.Contains(refused.Body.String(), "category_invalid") || store.calls != 0 ||
		strings.Contains(refused.Body.String(), badCategory) {
		t.Fatal("ineligible category was disclosed or persisted")
	}
}

// UR-265-0 criterion f35ff28b-9ace-4384-9b3f-be98216bc93d; TestCase 051d082c-1e93-40cf-b0da-56cf8b165aac.
func TestReportPostRoute(t *testing.T) {
	server, session, _, store := reportFixture(t)
	input, _ := getReportForm(t, server, session)
	response := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), session, nil)
	expectResponse(t, response, http.StatusSeeOther, "/workspace?project="+pilotProject+"&issue="+newIssue)
	if store.calls != 1 || store.report.Description != "Example\r\nmultiline" || store.initial.Status != "new" {
		t.Fatal("report did not reach persistence with the expected values")
	}
}

// SR-321-0 criterion 806f09aa-633e-47ce-9068-0691982ce49e; TestCase bb8fa2e5-a6d7-40d1-b6a4-e6e8f0d74331.
func TestReportAuthorizationBeforeWrites(t *testing.T) {
	server, session, projects, store := reportFixture(t)
	input, _ := getReportForm(t, server, session)
	fails := func(token, code string, status int) {
		t.Helper()
		w := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), token, nil)
		expectResponse(t, w, status, "")
		if !strings.Contains(w.Body.String(), `data-error-code="`+code+`"`) ||
			strings.Contains(w.Body.String(), "Eligible") || store.calls != 0 {
			t.Fatal("refusal exposed reporting options or reached storage")
		}
	}
	fails("", "session_required", http.StatusUnauthorized)
	other, _, _ := server.sessions.Begin("reporter", testPassword, "")
	fails(other, "invalid_form_token", http.StatusForbidden)
	input.Set("project", badCategory)
	fails(session, "invalid_form_token", http.StatusForbidden)
	input.Set("project", pilotProject)
	projects.available = false
	fails(session, "report_forbidden", http.StatusForbidden)
}

// SR-321-0 criterion 81a151eb-98cc-4ab6-8e43-c5c002b87309; TestCase d012e9e2-6ca5-4779-8108-a724effc8976.
func TestReportValidationAndBodyLimits(t *testing.T) {
	server, session, _, store := reportFixture(t)
	input, _ := getReportForm(t, server, session)
	valid := input.Encode()
	response := visit(server, http.MethodPost, "/workspace/issues", valid, session, func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
	})
	expectResponse(t, response, http.StatusUnsupportedMediaType, "")
	if !strings.Contains(response.Body.String(), "unsupported_form") {
		t.Fatal("missing media refusal code")
	}
	for _, query := range []string{
		"project=" + pilotProject + "&category=%",
		"project=" + pilotProject + "&category=not-a-uuid",
		"project=" + pilotProject + "&summary=%00",
		"project=" + pilotProject + "&summary=%FF",
		valid + "&summary=duplicated",
	} {
		result := visit(server, http.MethodPost, "/workspace/issues", query, session, nil)
		expectResponse(t, result, http.StatusBadRequest, "")
		if !strings.Contains(result.Body.String(), "invalid_report") {
			t.Fatal("missing malformed form refusal code")
		}
	}
	tooBig := visit(server, http.MethodPost, "/workspace/issues", strings.Repeat("%", maxReportBytes+1), session, nil)
	expectResponse(t, tooBig, http.StatusRequestEntityTooLarge, "")
	if !strings.Contains(tooBig.Body.String(), "report_too_large") {
		t.Fatal("missing overflow refusal code")
	}
	input.Set("category", badCategory)
	input.Set("summary", "")
	input.Set("description", " ")
	input.Set("steps", strings.Repeat("x", 65536))
	input.Set("additional", strings.Repeat("y", 65536))
	result := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), session, nil)
	expectResponse(t, result, http.StatusUnprocessableEntity, "")
	codes := regexp.MustCompile(`data-error-code="([^"]+)"`).FindAllStringSubmatch(result.Body.String(), -1)
	want := []string{"category_invalid", "summary_invalid", "description_invalid", "steps_invalid", "additional_invalid"}
	if len(codes) != len(want) || store.calls != 0 || !strings.Contains(result.Body.String(), input.Get("submission_key")) {
		t.Fatal("simultaneous field errors did not preserve the form without a write")
	}
	for i, code := range want {
		if codes[i][1] != code {
			t.Fatal("simultaneous field errors were rendered in the wrong order")
		}
	}
	input.Set("category", "")
	input.Set("summary", "  <strong>preserve me</strong>  ")
	input.Set("description", "Example")
	input.Set("steps", "")
	input.Set("additional", "")
	emptyCategory := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), session, nil)
	expectResponse(t, emptyCategory, http.StatusUnprocessableEntity, "")
	if !strings.Contains(emptyCategory.Body.String(), "category_invalid") || strings.Contains(emptyCategory.Body.String(), "<strong>") ||
		!strings.Contains(emptyCategory.Body.String(), "&lt;strong&gt;") || store.calls != 0 {
		t.Fatal("missing-category refusal did not retain escaped input")
	}

	input.Set("category", pilotCategory)
	input.Set("summary", strings.Repeat("🌿", 128))
	full := strings.Repeat("🌿", 65535)
	input.Set("description", full)
	input.Set("steps", full)
	input.Set("additional", full)
	if len(input.Encode()) >= maxReportBytes {
		t.Fatal("fixture unexpectedly exceeded the encoded limit")
	}
	accepted := visit(server, http.MethodPost, "/workspace/issues", input.Encode(), session, nil)
	expectResponse(t, accepted, http.StatusSeeOther, "/workspace?project="+pilotProject+"&issue="+newIssue)
	if store.calls != 1 || store.report.Description != full || store.report.Steps != full || store.report.Additional != full {
		t.Fatal("maximum decoded Unicode form was rejected or truncated")
	}
}
