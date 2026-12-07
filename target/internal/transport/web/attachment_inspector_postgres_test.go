package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// Epic 946 S1 criterion fe2aa312-a672-5e28-8031-d4d944330d27; TestCase eaaf675b-e4b3-461b-afad-04ac5e19dcfc.
func TestAttachmentContentPostgresAuthorization(t *testing.T) {
	db := openWorkspaceQueueDB(t)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachIssueRead(issues.NewReading(reader))
	db.server.AttachAttachmentReader(reader)
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25),($1,$3,25)`,
		publicProject, firstActor, secondActor)
	db.insert(t, 901, publicProject, foreignCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.insert(t, 905, publicProject, foreignCategory, firstActor, "new", "private", "2025-01-15", "2025-01-15", false)
	db.insert(t, 906, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	issue, note := workspaceFixtureID(901), workspaceFixtureID(902)
	publicFile, privateFile := workspaceFixtureID(903), workspaceFixtureID(904)
	privateIssue, membershipIssue := workspaceFixtureID(905), workspaceFixtureID(906)
	privateIssueFile, membershipFile := workspaceFixtureID(907), workspaceFixtureID(908)
	retiredControlFile := workspaceFixtureID(909)
	db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility)
		VALUES ($1,$2,$3,'Scoped conversation','private')`, note, issue, firstActor)
	db.exec(t, `INSERT INTO issue_attachments (id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,NULL,$3,'common-proof.txt','text/plain',1,'x'::bytea),
		       ($4,$2,$5,$3,'hidden-proof.txt','text/plain',1,'y'::bytea),
		       ($6,$2,$5,$3,'retired-control.txt','text/plain',1,'r'::bytea)`,
		publicFile, issue, firstActor, privateFile, note, retiredControlFile)
	db.exec(t, `INSERT INTO issue_attachments (id,issue_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,$3,'private-issue.txt','text/plain',1,'p'::bytea),
		       ($4,$5,$3,'membership-issue.txt','text/plain',1,'m'::bytea)`,
		privateIssueFile, privateIssue, firstActor, membershipFile, membershipIssue)
	db.exec(t, `INSERT INTO issue_attachment_activity (issue_id,note_id,actor_id,event_type,created_at)
		VALUES ($1,NULL,$3,'attachment_uploaded','2025-01-01 01:01:01+00'),
		       ($1,$2,$4,'attachment_uploaded','2025-02-01 01:01:01+00'),
		       ($1,$2,$3,'attachment_uploaded','2025-02-02 01:01:01+00'),
		       ($1,$2,$3,'attachment_removed','2025-02-03 01:01:01+00')`, issue, note, secondActor, firstActor)
	// A note-plus-file form produces both note_added and attachment_uploaded.
	db.exec(t, `INSERT INTO issue_note_activity (issue_id,note_id,actor_id,event_type,created_at)
		VALUES ($1,$2,$3,'note_added','2025-02-02 01:01:01+00')`, issue, note, secondActor)

	listener := httptest.NewTLSServer(db.server)
	t.Cleanup(listener.Close)
	get := func(t *testing.T, path, token string, status int) string {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, listener.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Host = testAuthority
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		response, err := listener.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status {
			t.Fatalf("GET %s: %d %v (%s), want %d", path, response.StatusCode, err, body, status)
		}
		return string(body)
	}
	snapshot := func(t *testing.T) string {
		t.Helper()
		var rows string
		if err := db.admin.QueryRow(context.Background(), `SELECT jsonb_build_array(
			(SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM issues i),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_history h),
			(SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM issue_notes n),
			(SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM issue_note_activity h),
			(SELECT jsonb_agg(to_jsonb(f) ORDER BY f.id) FROM issue_attachments f),
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_attachment_activity a)
		)::text`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	content := func(parent, file string) string {
		return issueDetailPath + parent + "/attachments/" + file + "/content"
	}
	before := snapshot(t)
	if got := get(t, content(privateIssue, privateIssueFile), db.session, 200); got != "p" {
		t.Fatal("authorized private-issue attachment bytes changed")
	}
	unavailable := get(t, content(privateIssue, privateIssueFile), db.otherSession, 404)
	if got := get(t, content(issue, privateIssueFile), db.otherSession, 404); got != unavailable {
		t.Fatal("wrong parent revealed the file")
	}
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,25)`, pilotProject, secondActor)
	if got := get(t, content(membershipIssue, membershipFile), db.otherSession, 200); got != "m" {
		t.Fatal("authorized project member did not receive expected bytes")
	}
	db.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2`, pilotProject, secondActor)
	if got := get(t, content(membershipIssue, membershipFile), db.otherSession, 404); got != unavailable {
		t.Fatal("revoked project access revealed the attachment")
	}
	if got := snapshot(t); got != before {
		t.Fatal("attachment reads changed protected issue, note, history or file rows")
	}

	noteLink := issueDetailPath + issue + "/attachments/" + privateFile + "/content"
	publicLink := issueDetailPath + issue + "/attachments/" + publicFile + "/content"
	retiredLink := content(issue, retiredControlFile)
	inspector := workspacePath + "?project=" + publicProject + "&issue=" + issue
	history := []attachmentHistoryRow{
		{"attachment_uploaded", "observer", "", "2025-01-01T01:01:01Z"},
		{"attachment_uploaded", "reporter", note, "2025-02-01T01:01:01Z"},
		{"attachment_uploaded", "observer", note, "2025-02-02T01:01:01Z"},
		{"note_added", "observer", note, ""},
		{"attachment_removed", "observer", note, "2025-02-03T01:01:01Z"},
	}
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
			before := snapshot(t)
			markup := get(t, inspector, step.token, 200)
			if !strings.Contains(markup, publicLink) || !strings.Contains(markup, "common-proof.txt") {
				t.Fatal("authorized Inspector omitted the issue attachment")
			}
			if strings.Contains(markup, noteLink) != step.canReadPrivate || strings.Contains(markup, "hidden-proof.txt") != step.canReadPrivate {
				t.Fatalf("Inspector note file visibility, want %v", step.canReadPrivate)
			}
			api := get(t, issueDetailPath+issue, step.token, 200)
			if !strings.Contains(api, "common-proof.txt") || strings.Contains(api, "hidden-proof.txt") != step.canReadPrivate {
				t.Fatalf("API attachment metadata does not match Inspector authorization, want private=%v", step.canReadPrivate)
			}
			assertAttachmentHistory(t, markup, api, history, step.canReadPrivate)
			if got := get(t, publicLink, step.token, 200); got != "x" {
				t.Fatal("issue attachment bytes changed")
			}
			if step.canReadPrivate {
				if got := get(t, noteLink, step.token, 200); got != "y" {
					t.Fatal("visible note attachment bytes changed")
				}
			} else if got := get(t, noteLink, step.token, 404); got != unavailable {
				t.Fatal("hidden note attachment response revealed a difference")
			}
			if got := snapshot(t); got != before {
				t.Fatal("read changed protected issue, note, history or file rows")
			}
		})
	}
	db.exec(t, "UPDATE issue_notes SET visibility='public' WHERE id=$1", note)
	db.exec(t, "DELETE FROM issue_attachments WHERE id=$1", privateFile)
	before = snapshot(t)
	if got := get(t, noteLink, db.otherSession, 404); got != unavailable {
		t.Fatal("removed attachment remains readable")
	}
	if got := get(t, retiredLink, db.otherSession, 200); got != "r" {
		t.Fatal("published sibling attachment is missing before note retirement")
	}
	if got := snapshot(t); got != before {
		t.Fatal("reads of removed and published attachment changed protected rows")
	}
	db.exec(t, "UPDATE issue_notes SET note='', retired_at=now(), version=version+1 WHERE id=$1", note)
	before = snapshot(t)
	markup := get(t, inspector, db.otherSession, 200)
	api := get(t, issueDetailPath+issue, db.otherSession, 200)
	assertAttachmentHistory(t, markup, api, history, false)
	if strings.Contains(markup, retiredLink) || strings.Contains(markup, "retired-control.txt") || strings.Contains(api, "retired-control.txt") {
		t.Fatal("retired note attachment metadata remains visible")
	}
	if got := get(t, retiredLink, db.otherSession, 404); got != unavailable {
		t.Fatal("retired note attachment bytes remain visible")
	}
	if got := snapshot(t); got != before {
		t.Fatal("retired-note reads changed protected issue, note, history or file rows")
	}
}

type attachmentHistoryRow struct{ event, actor, noteID, occurredAt string }

func assertAttachmentHistory(t *testing.T, markup, api string, expected []attachmentHistoryRow, showNote bool) {
	t.Helper()
	var details issues.Details
	if err := json.Unmarshal([]byte(api), &details); err != nil {
		t.Fatal(err)
	}
	apiCounts := make(map[attachmentHistoryRow]int)
	for _, event := range details.History {
		switch event.Type {
		case "attachment_uploaded", "note_added", "attachment_removed":
			row := attachmentHistoryRow{event: event.Type, actor: event.Actor}
			if event.OccurredAt != nil {
				row.occurredAt = event.OccurredAt.Format(time.RFC3339)
			}
			apiCounts[row]++
		}
	}
	wantCounts := make(map[attachmentHistoryRow]int)
	for _, row := range expected {
		want := 0
		if row.noteID == "" || showNote {
			want = 1
			wantCounts[attachmentHistoryRow{event: row.event, actor: row.actor, occurredAt: row.occurredAt}]++
		}
		header := `<li data-history-type="` + row.event + `"`
		if row.noteID != "" {
			header += ` data-note-id="` + row.noteID + `"`
		}
		prefix := header + ">" + row.event + " · " + row.actor
		if row.occurredAt != "" {
			prefix += ` · <time datetime="` + row.occurredAt + `">`
		} else {
			prefix += "</li>"
		}
		if got := strings.Count(markup, prefix); got != want {
			t.Fatalf("Inspector history row %+v appeared %d times, want %d", row, got, want)
		}
		if want == 0 && (strings.Contains(markup, header) || row.occurredAt != "" && strings.Contains(markup, row.occurredAt)) {
			t.Fatalf("Inspector leaked protected history type or time for %+v", row)
		}
	}
	if !reflect.DeepEqual(apiCounts, wantCounts) {
		t.Fatalf("API history = %+v, want %+v", apiCounts, wantCounts)
	}
}
