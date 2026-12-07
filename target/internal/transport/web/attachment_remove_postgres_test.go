package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

const (
	removeFileA    = "94640000-0000-4000-8000-000000000001"
	removeFileB    = "94640000-0000-4000-8000-000000000002"
	removeNoteFile = "94640000-0000-4000-8000-000000000003"
)

func newAttachmentRemovalFixture(t *testing.T) attachmentUploadFixture {
	t.Helper()
	f := newAttachmentUploadFixture(t)
	f.exec(t, "GRANT DELETE ON issue_attachments TO "+f.role)
	reader := issuepostgres.NewIssueReader(f.pool, projectpostgres.New(f.pool), app.IssueProfiles{Identity: f.server.sessions})
	if err := f.server.AttachAttachmentRemoval(reader); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO issue_attachments(id,issue_id,note_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$5,NULL,$6,'remove.txt','text/plain',3,'one'),($2,$5,NULL,$7,'sibling.txt','text/plain',3,'two'),
		($3,$5,$4,$6,'note-file.txt','text/plain',3,'abc')`, removeFileA, removeFileB, removeNoteFile, uploadNote, uploadIssueA, firstActor, secondActor)
	return f
}

func removalRequest(t *testing.T, f attachmentUploadFixture, method, path, session, body string, tokens ...string) (int, string, http.Header) {
	t.Helper()
	return requestRemovalFromOrigin(t, f, method, path, session, body, testOrigin, tokens...)
}

func requestRemovalFromOrigin(t *testing.T, f attachmentUploadFixture, method, path, session, body, origin string, tokens ...string) (int, string, http.Header) {
	t.Helper()
	request, err := http.NewRequest(method, f.https.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = testAuthority
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	if method != http.MethodGet && origin != "" {
		request.Header.Set("Origin", origin)
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, token := range tokens {
		request.Header.Add(attachmentConfirmationHeader, token)
	}
	client := *f.https.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data), response.Header
}

func removalProof(t *testing.T, f attachmentUploadFixture, path, session string, status int) string {
	t.Helper()
	actual, body, headers := removalRequest(t, f, http.MethodGet, path+"/removal-confirmation", session, "")
	if actual != status || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("removal confirmation %s = %d %s, want %d no-store", path, actual, body, status)
	}
	if status != 200 {
		if strings.Contains(body, "confirmation\"") {
			t.Fatal("an ineligible response exposed a confirmation")
		}
		return ""
	}
	var payload struct {
		Confirmation string    `json:"confirmation"`
		ExpiresAt    time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil || payload.Confirmation == "" ||
		!payload.ExpiresAt.Equal(f.server.attachmentRemoval.now().Add(attachmentRemovalLifetime)) {
		t.Fatalf("invalid confirmation payload %s: %v", body, err)
	}
	return payload.Confirmation
}

// bcf92f6a-c1ed-439b-aa88-8b6854a41118 verifies the normal HTTP and Inspector confirmation paths.
func TestAttachmentRemovalHTTPConfirmation(t *testing.T) {
	f := newAttachmentRemovalFixture(t)
	issuedAt := time.Now()
	f.server.attachmentRemoval.now = func() time.Time { return issuedAt }
	api := attachmentRemovalPath(uploadIssueA, removeFileA)
	mine := attachmentRemovalPath(uploadIssueA, removeFileB)
	note := attachmentRemovalPath(uploadIssueA, removeNoteFile)
	f.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", publicProject, firstActor)
	assert := func(method, path, session string, status int, tokens ...string) {
		t.Helper()
		got, body, _ := removalRequest(t, f, method, path, session, "", tokens...)
		if got != status {
			t.Fatalf("%s %s got %d %s, want %d", method, path, got, body, status)
		}
	}
	removalProof(t, f, mine, f.otherSession, 403)
	removalProof(t, f, api, f.otherSession, 403)
	f.exec(t, "UPDATE issue_attachment_upload_policies SET allow_owner_remove=true WHERE project_id=$1", publicProject)
	removalProof(t, f, mine, f.otherSession, 200)
	foreignSessionToken := removalProof(t, f, mine, f.session, 200)
	assert(http.MethodDelete, mine, f.otherSession, 403, foreignSessionToken)
	removalProof(t, f, api, f.otherSession, 403)
	removalProof(t, f, note, f.otherSession, 404)
	assert(http.MethodDelete, note, f.otherSession, 404, "malformed")

	token := removalProof(t, f, api, f.session, 200)
	assert(http.MethodDelete, api, f.session, 403, "malformed")
	assert(http.MethodDelete, api, f.session, 403, token, token)
	assert(http.MethodDelete, mine, f.session, 403, token)
	assert(http.MethodDelete, attachmentRemovalPath(uploadIssueB, removeFileA), f.session, 404, token)
	f.exec(t, "UPDATE issues SET status='resolved' WHERE id=$1", uploadIssueA)
	assert(http.MethodDelete, api, f.session, 403, token)
	f.exec(t, "UPDATE issues SET status='new' WHERE id=$1", uploadIssueA)
	assert(http.MethodDelete, api, f.session, 409, token)

	issuedAt = time.Now().Add(-attachmentRemovalLifetime)
	expired := removalProof(t, f, api, f.session, 200)
	assert(http.MethodDelete, api, f.session, 409, expired)
	issuedAt = time.Now()
	recycled := removalProof(t, f, mine, f.session, 200)
	f.exec(t, `DELETE FROM issue_attachments WHERE id=$1`, removeFileB)
	f.exec(t, `INSERT INTO issue_attachments(id,issue_id,uploader_id,filename,media_type,byte_count,bytes)
		VALUES ($1,$2,$3,'sibling.txt','text/plain',3,'two')`, removeFileB, uploadIssueA, secondActor)
	assert(http.MethodDelete, mine, f.session, 409, recycled)
	noteToken := removalProof(t, f, note, f.session, 200)
	f.exec(t, "UPDATE issue_notes SET version=version+1 WHERE id=$1", uploadNote)
	assert(http.MethodDelete, note, f.session, 409, noteToken)
	assert(http.MethodGet, note+"/content", f.session, 200)

	status, body, _ := removalRequest(t, f, http.MethodGet, note+"/remove", f.session, "")
	form := regexp.MustCompile(`name="confirmation" value="([A-Za-z0-9._-]+)"`).FindStringSubmatch(body)
	if status != 200 || len(form) != 2 || !strings.Contains(body, "note-file.txt") || !strings.Contains(body, "Cancel") {
		t.Fatalf("Inspector confirmation %d %s", status, body)
	}
	encoded := url.Values{"confirmation": []string{form[1]}}.Encode()
	for _, origin := range []string{"", "https://foreign.invalid"} {
		status, body, _ := requestRemovalFromOrigin(t, f, http.MethodPost, note+"/remove", f.session, encoded, origin)
		if status != http.StatusForbidden {
			t.Fatalf("Inspector removal with Origin %q = %d %s", origin, status, body)
		}
	}
	var files, events int
	if err := f.admin.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM issue_attachments
		WHERE (id=$1 AND bytes='one') OR (id=$2 AND bytes='two') OR (id=$3 AND bytes='abc')),
		(SELECT count(*) FROM issue_attachment_activity)`, removeFileA, removeFileB, removeNoteFile).Scan(&files, &events); err != nil || files != 3 || events != 0 {
		t.Fatalf("refusal batch changed files or activity: files=%d events=%d err=%v", files, events, err)
	}
	status, body, headers := removalRequest(t, f, http.MethodPost, note+"/remove", f.session, encoded)
	if status != 303 || !strings.Contains(headers.Get("Location"), uploadIssueA) {
		t.Fatalf("Inspector removal %d %s", status, body)
	}
	assert(http.MethodGet, note+"/content", f.session, 404)
	assert(http.MethodGet, mine+"/content", f.session, 200)
	assert(http.MethodDelete, api, f.session, 204, removalProof(t, f, api, f.session, 200))
	assert(http.MethodDelete, api, f.session, 404, token)
}

// b7c09cd9-825f-4a08-bbe3-423f6037c713 verifies rollback and durable source exclusion.
func TestAttachmentRemovalPostgresAtomicScope(t *testing.T) {
	f := newAttachmentRemovalFixture(t)
	issue := uploadIssueA
	path := attachmentRemovalPath(issue, removeNoteFile)
	issuedAt := time.Now()
	f.server.attachmentRemoval.now = func() time.Time { return issuedAt }
	f.exec(t, `INSERT INTO issue_attachment_source_aliases(source_instance,source_entity,source_file_id,attachment_id)
		VALUES ('legacy-a','note_file','172',$1)`, removeNoteFile)
	type retainedState struct {
		siblings, note, issues string
		updatedAt              time.Time
	}
	snapshot := func() retainedState {
		t.Helper()
		var state retainedState
		err := f.admin.QueryRow(context.Background(), `SELECT
			(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id)::text FROM issue_attachments a WHERE a.id IN ($1,$2)),
			(SELECT to_jsonb(n)::text FROM issue_notes n WHERE n.id=$3),
			(SELECT jsonb_agg(CASE WHEN i.id=$4 THEN to_jsonb(i)-'updated_at' ELSE to_jsonb(i) END ORDER BY i.id)::text FROM issues i),
			(SELECT updated_at FROM issues WHERE id=$4)`, removeFileA, removeFileB, uploadNote, issue).Scan(
			&state.siblings, &state.note, &state.issues, &state.updatedAt)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	f.exec(t, `CREATE FUNCTION reject_attachment_removal() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture remove event fault'; END; $$;
		CREATE TRIGGER reject_attachment_removal BEFORE INSERT ON issue_attachment_activity
		FOR EACH ROW EXECUTE FUNCTION reject_attachment_removal();`)
	token := removalProof(t, f, path, f.session, 200)
	status, body, _ := removalRequest(t, f, http.MethodDelete, path, f.session, "", token)
	if status != 500 {
		t.Fatalf("faulted removal = %d %s", status, body)
	}
	var alias *string
	if err := f.admin.QueryRow(context.Background(), "SELECT attachment_id::text FROM issue_attachment_source_aliases").Scan(&alias); err != nil || alias == nil || *alias != removeNoteFile {
		t.Fatalf("faulted removal changed source alias: %v %v", alias, err)
	}
	status, body, _ = removalRequest(t, f, http.MethodGet, path+"/content", f.session, "")
	if status != 200 || body != "abc" {
		t.Fatalf("faulted removal changed bytes: %d %q", status, body)
	}
	if after := snapshot(); after != before {
		t.Fatalf("faulted removal changed sibling, note, or issue state: before=%+v after=%+v", before, after)
	}
	f.exec(t, `DROP TRIGGER reject_attachment_removal ON issue_attachment_activity`)
	for _, want := range []int{204, 404} {
		status, body, _ := removalRequest(t, f, http.MethodDelete, path, f.session, "", token)
		if status != want {
			t.Fatalf("removal = %d %s, want %d", status, body, want)
		}
	}
	after := snapshot()
	if after.siblings != before.siblings || after.note != before.note || after.issues != before.issues || !after.updatedAt.After(before.updatedAt) {
		t.Fatalf("successful removal changed retained state or failed to advance the owning issue timestamp: before=%+v after=%+v", before, after)
	}
	type counts struct{ attachments, note, events, aliases int }
	var got counts
	err := f.admin.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM issue_attachments WHERE id IN ($1,$2)),
		(SELECT count(*) FROM issue_notes WHERE id=$3 AND retired_at IS NULL),
		(SELECT count(*) FROM issue_attachment_activity WHERE issue_id=$4 AND note_id=$3 AND actor_id=$5 AND event_type='attachment_removed'),
		(SELECT count(*) FROM issue_attachment_source_aliases WHERE source_instance='legacy-a' AND source_entity='note_file' AND source_file_id='172' AND attachment_id IS NULL)`,
		removeFileA, removeFileB, uploadNote, issue, firstActor).Scan(&got.attachments, &got.note, &got.events, &got.aliases)
	if err != nil || !reflect.DeepEqual(got, counts{2, 1, 1, 1}) {
		t.Fatalf("expected siblings, active note, one scoped event and one retired alias: %+v %v", got, err)
	}
	if _, err := f.admin.Exec(context.Background(), "UPDATE issue_attachment_source_aliases SET attachment_id=$1", removeFileB); err == nil {
		t.Fatal("retired source rebound to a different file")
	}
	testAttachmentRemovalWithdrawal(t)
}

func testAttachmentRemovalWithdrawal(t *testing.T) {
	for _, order := range []struct {
		name                  string
		withdrawalFirst       bool
		status, files, events int
	}{
		{"withdrawal commits first", true, 404, 3, 0}, {"guarded removal commits first", false, 204, 2, 1},
	} {
		t.Run(order.name, func(t *testing.T) {
			f := newAttachmentRemovalFixture(t)
			issuedAt := time.Now()
			f.server.attachmentRemoval.now = func() time.Time { return issuedAt }
			path := attachmentRemovalPath(uploadIssueA, removeFileA)
			token := removalProof(t, f, path, f.session, 200)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cfg, err := pgx.ParseConfig(os.Getenv("MANTIS_PILOT_PG_DSN"))
			if err != nil {
				t.Fatal(err)
			}
			operatorName := f.schema + "_operator"
			cfg.RuntimeParams["application_name"] = operatorName
			cfg.RuntimeParams["search_path"] = f.schema
			operator, err := pgx.ConnectConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer operator.Close(context.Background())
			withdraw := func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "UPDATE projects SET is_public=false WHERE id=$1", publicProject); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", publicProject, firstActor)
				return err
			}
			remove := func() <-chan int {
				status := make(chan int, 1)
				go func() {
					defer close(status)
					result, _, _ := removalRequest(t, f, http.MethodDelete, path, f.session, "", token)
					status <- result
				}()
				return status
			}
			var pending <-chan int
			if order.withdrawalFirst {
				tx, err := operator.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if err := withdraw(tx); err != nil {
					t.Fatal(err)
				}
				pending = remove()
				waitForAttachmentAdvisory(t, f.admin, f.schema)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				pauseKey := f.schema + "_remove_pause"
				const release = "SELECT pg_advisory_unlock(hashtextextended($1, 0))"
				f.exec(t, "SELECT pg_advisory_lock(hashtextextended($1, 0))", pauseKey)
				defer f.admin.Exec(context.Background(), release, pauseKey)
				f.exec(t, `CREATE FUNCTION pause_attachment_removal() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN PERFORM pg_advisory_xact_lock(hashtextextended(TG_TABLE_SCHEMA || '_remove_pause', 0)); RETURN NEW; END $$;
				CREATE TRIGGER pause_attachment_removal BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION pause_attachment_removal();`)
				pending = remove()
				waitForAttachmentAdvisory(t, f.admin, f.schema)
				withdrawal := make(chan error, 1)
				go func() {
					tx, err := operator.Begin(ctx)
					if err == nil {
						defer tx.Rollback(context.Background())
						err = withdraw(tx)
						if err == nil {
							err = tx.Commit(ctx)
						}
					}
					withdrawal <- err
				}()
				waitForAttachmentAdvisory(t, f.admin, operatorName)
				f.exec(t, release, pauseKey)
				if err := <-withdrawal; err != nil {
					t.Fatal(err)
				}
			}
			if status := <-pending; status != order.status {
				t.Fatalf("concurrent removal status %d, want %d", status, order.status)
			}
			f.assertCounts(t, order.files, order.events, 0)
			removalProof(t, f, path, f.session, 404)
		})
	}
}
