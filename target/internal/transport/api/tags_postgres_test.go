package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestNativeIssueTagsReconcileAndCatalog(t *testing.T) {
	f := openTokenFixture(t)
	attachEpic966Fixture(t, f)
	if _, err := f.admin.Exec(context.Background(),
		"GRANT SELECT, INSERT, UPDATE, DELETE ON tag_definitions, issue_tag_associations, issue_tag_policies TO "+f.role); err != nil {
		t.Fatalf("grant tag tables: %v", err)
	}
	reader := projectstore.New(f.pool)
	issueReader := reportstore.NewIssueReader(f.pool, reader, app.IssueProfiles{Identity: f.sessions})
	f.api.AttachTags(issueReader)

	const (
		projID  = "94810000-0000-4000-8000-000000000001"
		catID   = "94810000-0000-4000-8000-000000000002"
		issueID = "94810000-0000-4000-8000-000000000003"
	)
	f.exec(t, `INSERT INTO projects (id, name, enabled, is_public) VALUES ($1::uuid, 'TagsProj', true, false)`, projID)
	f.exec(t, `INSERT INTO project_categories (id, project_id, name, enabled) VALUES ($1::uuid, $2::uuid, 'Bug', true)`, catID, projID)
	f.exec(t, `INSERT INTO project_members (project_id, actor_id, role_level) VALUES ($1::uuid, $2, 70)`, projID, ownerID)
	f.exec(t, `INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, 'TagTest', 'd', '', '', 'new', 'open', 'public')`,
		issueID, projID, catID, ownerID)

	tok := issueTestToken(t, f, ownerID, []string{projID}, []string{"issue-read", "issue-report"})

	wPut := httptest.NewRecorder()
	f.handler.ServeHTTP(wPut, nativeIssueReq(http.MethodPut, "/api/v1/issues/"+issueID+"/tags", tok, `{"tags":["alpha","beta"]}`, nil))
	if wPut.Code != http.StatusOK || !strings.Contains(wPut.Body.String(), `"alpha"`) || !strings.Contains(wPut.Body.String(), `"beta"`) {
		t.Fatalf("PUT tags: %d %s", wPut.Code, wPut.Body.String())
	}

	wCat := httptest.NewRecorder()
	f.handler.ServeHTTP(wCat, nativeIssueReq(http.MethodGet, "/api/v1/tags?q=alp", tok, "", nil))
	if wCat.Code != http.StatusOK || !strings.Contains(wCat.Body.String(), `"alpha"`) {
		t.Fatalf("GET tags: %d %s", wCat.Code, wCat.Body.String())
	}
}
