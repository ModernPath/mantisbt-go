package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const numericJumpEndpoint = "/workspace/issues/jump"

type recordingNumericJump struct {
	actor   string
	numbers []int32
}

func (r *recordingNumericJump) LookupLegacyIssue(_ context.Context, actor string, number int32) (issues.IssueLocation, error) {
	r.actor = actor
	r.numbers = append(r.numbers, number)
	if number != 701 {
		return issues.IssueLocation{}, issues.ErrIssueUnavailable
	}
	return issues.IssueLocation{IssueID: newIssue, ProjectID: pilotProject}, nil
}

func numericJumpFields(t *testing.T, server *Server, session, workspace string) url.Values {
	t.Helper()
	page := visit(server, http.MethodGet, workspace, "", session, nil)
	expectResponse(t, page, http.StatusOK, "")
	form := regexp.MustCompile(`(?s)<form id="numeric-jump-form".*?</form>`).FindString(page.Body.String())
	for _, expected := range []string{
		`action="` + numericJumpEndpoint + `"`, `name="reference"`, `>Jump to issue`,
	} {
		expectWorkspaceText(t, form, expected)
	}
	signed := regexp.MustCompile(`name="form_token" value="([^"]+)"`).FindStringSubmatch(form)
	if len(signed) != 2 {
		t.Fatal("numeric jump form has no proof")
	}
	return url.Values{"form_token": {signed[1]}}
}

func TestRehearsalNumericJumpTransport(t *testing.T) {
	server, session, _, _ := reportFixture(t)
	page := visit(server, http.MethodGet, workspacePath, "", session, nil)
	if strings.Contains(page.Body.String(), "numeric-jump-form") {
		t.Fatal("jump form shown with flag off")
	}
	expectResponse(t, visit(server, http.MethodPost, numericJumpEndpoint, "", session, nil), http.StatusNotFound, "")
	lookup := &recordingNumericJump{}
	if err := server.AttachRehearsalNumericJump(lookup); err != nil {
		t.Fatal(err)
	}
	fields := numericJumpFields(t, server, session, workspacePath)
	post := func() (int, string, string) {
		response := visit(server, http.MethodPost, numericJumpEndpoint, fields.Encode(), session, nil)
		return response.Code, response.Header().Get("Location"), response.Body.String()
	}
	expectResponse(t, visit(server, http.MethodPost, numericJumpEndpoint, "%broken", "", func(r *http.Request) {
		r.Header.Del("Origin")
	}), http.StatusUnauthorized, "")
	expectResponse(t, visit(server, http.MethodGet, numericJumpEndpoint, "", session, nil), http.StatusMethodNotAllowed, "")
	noRef, _, bad := post()
	if noRef != http.StatusBadRequest || !strings.Contains(bad, "invalid_issue_reference") {
		t.Fatal("missing reference did not have its exact error")
	}
	for _, values := range [][]string{{"text without digits"}, {"🙂 ٧٠١"}, {"701", "702"}, {strings.Repeat("x", 513) + "701"}} {
		fields["reference"] = values
		if status, _, body := post(); status != http.StatusBadRequest || body != bad {
			t.Fatal("invalid reference did not have the same generic invalid response")
		}
	}
	fields.Set("reference", "701")
	expectResponse(t, visit(server, http.MethodPost, numericJumpEndpoint, fields.Encode(), session, func(r *http.Request) {
		r.Header.Add("Origin", testOrigin)
	}), http.StatusForbidden, "")
	otherSession, accepted, err := server.sessions.Begin("reporter", testPassword, "")
	if err != nil || !accepted {
		t.Fatal("could not initialize second fixture session")
	}
	expectResponse(t, visit(server, http.MethodPost, numericJumpEndpoint, fields.Encode(), otherSession, nil), http.StatusForbidden, "")
	expectResponse(t, visit(server, http.MethodPost, numericJumpEndpoint, strings.Repeat("x", 8193), session, nil), http.StatusRequestEntityTooLarge, "")
	if len(lookup.numbers) != 0 {
		t.Fatal("invalid forms reached Issues")
	}
	location := workspacePath + "?issue=" + newIssue + "&project=" + pilotProject
	for _, reference := range []string{"701", "Číslo 000701, then 999", "🙂 ٧٠١ #701 / 702", strings.Repeat("0", 350) + "701"} {
		fields.Set("reference", reference)
		if status, redirect, _ := post(); status != http.StatusSeeOther || redirect != location {
			t.Fatalf("first ASCII number did not lead to canonical issue, status %d, Location %q", status, redirect)
		}
	}
	for _, reference := range []string{"missing-paste-marker #702", "missing-paste-marker #0 and 701", "missing-paste-marker #4294967997 and 701", "missing-paste-marker #" + strings.Repeat("9", 120)} {
		fields.Set("reference", reference)
		status, redirect, body := post()
		if status != http.StatusNotFound || redirect != "" || !strings.Contains(body, "issue_unavailable") || strings.Contains(body, "missing-paste-marker") {
			t.Fatal("unavailable alias did not return the uniform response")
		}
	}
	if len(lookup.numbers) != 5 || lookup.numbers[4] != 702 {
		t.Fatal("invalid storage-range aliases reached lookup or first-group selection changed")
	}
}

func TestRehearsalNumericJumpPostgres(t *testing.T) {
	db := openFilterDB(t)
	issuesReader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachIssueRead(issues.NewReading(issuesReader))
	if err := db.server.AttachRehearsalNumericJump(issuesReader); err != nil {
		t.Fatal(err)
	}
	db.issue(t, 701, firstActor, "Numeric owning-project issue", "", "", "", "new", "public")
	db.issue(t, 702, secondActor, "Private numeric marker", "", "", "", "new", "private")
	db.issue(t, 703, firstActor, "Revoked numeric marker", "", "", "", "new", "public")
	db.exec(t, "UPDATE issues SET project_id=$1,category_id=$2 WHERE legacy_issue_id=701", publicProject, foreignCategory)
	db.exec(t, `INSERT INTO project_issue_read_policies (project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($1,10,70,0,'none')`, pilotProject)
	form := numericJumpFields(t, db.server, db.session, workspacePath+"?project="+pilotProject)
	jump := func(reference string) (int, string, string) {
		form.Set("reference", reference)
		result := visit(db.server, http.MethodPost, numericJumpEndpoint, form.Encode(), db.session, nil)
		return result.Code, result.Header().Get("Location"), result.Body.String()
	}
	ctx := context.Background()
	fingerprint := func() string {
		t.Helper()
		var result string
		if err := db.admin.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT count(*) FROM issue_history), (SELECT count(*) FROM workspace_working_filters))::text`).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := fingerprint()
	const expectGood = http.StatusSeeOther
	status, redirect, _ := jump("ticket #000701 follows ref 702")
	location := workspacePath + "?issue=" + workspaceFixtureID(701) + "&project=" + publicProject
	if status != expectGood || redirect != location {
		t.Fatalf("unexpected cross-project jump %d %q", status, redirect)
	}
	inspector := visit(db.server, http.MethodGet, redirect, "", db.session, nil)
	expectResponse(t, inspector, http.StatusOK, "")
	expectWorkspaceText(t, inspector.Body.String(), "<h2>Numeric owning-project issue</h2>")
	hiddenStatus, hiddenRedirect, hiddenBody := jump("fixture-alias-marker #702")
	missingStatus, missingRedirect, missingBody := jump("fixture-alias-marker #704")
	if hiddenStatus != http.StatusNotFound || missingStatus != hiddenStatus || hiddenRedirect != "" ||
		missingRedirect != "" || missingBody != hiddenBody || strings.Contains(hiddenBody, "fixture-alias-marker") {
		t.Fatal("private and absent aliases had different or disclosing responses")
	}
	if revocable, _, _ := jump("703"); revocable != expectGood {
		t.Fatal("fixture did not start with access to the private project")
	}
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	if revoked, _, body := jump("703"); revoked != hiddenStatus || body != hiddenBody {
		t.Fatal("held form did not recheck current project membership")
	}
	if before != fingerprint() {
		t.Fatal("numeric navigation modified issue, history or working filter state")
	}
	checkUUID := func(id string, status int) {
		t.Helper()
		response := visit(db.server, http.MethodGet, issueDetailPath+id, "", db.session,
			func(r *http.Request) { r.RequestURI = issueDetailPath + id })
		expectResponse(t, response, status, "")
	}
	checkUUID("701", http.StatusNotFound)
	checkUUID(workspaceFixtureID(701), http.StatusOK)
}
