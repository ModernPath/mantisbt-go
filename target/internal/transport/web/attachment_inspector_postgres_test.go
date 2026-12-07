package web

import (
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestAttachmentInspectorUsesCurrentNoteVisibility(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachIssueRead(issues.NewReading(reader))
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25),($1,$3,25)`,
		publicProject, firstActor, secondActor)
	db.insert(t, 901, publicProject, foreignCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	issue, note := workspaceFixtureID(901), workspaceFixtureID(902)
	publicFile, privateFile := workspaceFixtureID(903), workspaceFixtureID(904)
	db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility)
		VALUES ($1,$2,$3,'Scoped conversation','private')`, note, issue, firstActor)
	db.exec(t, `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,NULL,$3,'common-proof.txt','text/plain',1,'x'::bytea),
		       ($4,$2,$5,$3,'hidden-proof.txt','text/plain',1,'y'::bytea)`, publicFile, issue, firstActor, privateFile, note)

	noteLink := issueDetailPath + issue + "/attachments/" + privateFile + "/content"
	publicLink := issueDetailPath + issue + "/attachments/" + publicFile + "/content"
	inspector := workspacePath + "?project=" + publicProject + "&issue=" + issue
	for _, step := range []struct {
		name, visibility, token string
		canReadPrivate          bool
	}{
		{"author reads private", "private", db.session, true},
		{"peer cannot read private", "private", db.otherSession, false},
		{"publication allows peer", "public", db.otherSession, true},
		{"privatization hides from peer", "private", db.otherSession, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			db.exec(t, "UPDATE issue_notes SET visibility=$1 WHERE id=$2", step.visibility, note)
			page := visit(db.server, http.MethodGet, inspector, "", step.token, nil)
			expectResponse(t, page, http.StatusOK, "")
			markup := page.Body.String()
			if !strings.Contains(markup, publicLink) || !strings.Contains(markup, "common-proof.txt") {
				t.Fatal("authorized Inspector omitted the issue attachment")
			}
			if strings.Contains(markup, noteLink) != step.canReadPrivate || strings.Contains(markup, "hidden-proof.txt") != step.canReadPrivate {
				t.Fatalf("Inspector note file visibility, want %v", step.canReadPrivate)
			}
			api := issueDetailPath + issue
			res := visit(db.server, http.MethodGet, api, "", step.token, func(r *http.Request) {
				r.RequestURI = api
			})
			expectResponse(t, res, http.StatusOK, "")
			if !strings.Contains(res.Body.String(), "common-proof.txt") || strings.Contains(res.Body.String(), "hidden-proof.txt") != step.canReadPrivate {
				t.Fatalf("API attachment metadata does not match Inspector authorization, want private=%v", step.canReadPrivate)
			}
		})
	}
}
