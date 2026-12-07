package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestAttachmentUploadNormalRouteIsProtected(t *testing.T) {
	server, _, _ := verifyProjectSessions(t)
	route := issueDetailPath + newIssue + "/attachments"
	response := visit(server, http.MethodPost, route, "", "", func(r *http.Request) {
		r.RequestURI = route
	})
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("normal attachment upload without a session = %d, want 401", response.Code)
	}
}

const (
	uploadIssueA = "94630000-0000-4000-8000-000000000001"
	uploadIssueB = "94630000-0000-4000-8000-000000000002"
	uploadNote   = "94630000-0000-4000-8000-000000000003"
)

type attachmentUploadFixture struct {
	queueDB
	https *httptest.Server
}

func newAttachmentUploadFixture(t *testing.T) attachmentUploadFixture {
	t.Helper()
	db := openWorkspaceQueueDB(t)
	seedReadIssue(t, db.reportingDB, uploadIssueA, publicProject, foreignCategory, firstActor, "public", "", "Upload issue one")
	seedReadIssue(t, db.reportingDB, uploadIssueB, publicProject, foreignCategory, firstActor, "public", "", "Upload issue two")
	db.exec(t, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,70),($1,$3,25)`, publicProject, firstActor, secondActor)
	db.exec(t, `INSERT INTO issue_notes (id,issue_id,author_id,note,visibility) VALUES ($1,$2,$3,'Existing private note','private')`, uploadNote, uploadIssueA, firstActor)
	db.exec(t, `INSERT INTO issue_attachment_upload_policies (project_id,max_file_bytes,max_files,media_types)
		VALUES ($1,128,2,'{"txt":"text/plain"}')`, publicProject)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT UPDATE (version) ON issue_notes TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_attachments, issue_attachment_activity, issue_attachment_upload_receipts TO "+db.role)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	db.server.AttachIssueRead(issues.NewReading(reader))
	db.server.AttachAttachmentReader(reader)
	if err := db.server.AttachAttachmentUpload(reader); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(db.server)
	t.Cleanup(server.Close)
	return attachmentUploadFixture{queueDB: db, https: server}
}

type preparedAttachmentUpload struct {
	NoteID        string                        `json:"note_id"`
	FormToken     string                        `json:"form_token"`
	SubmissionKey string                        `json:"submission_key"`
	Limits        issues.AttachmentUploadLimits `json:"limits"`
}

func (f attachmentUploadFixture) lookupProof(t *testing.T, issue, note, session string, status int) preparedAttachmentUpload {
	t.Helper()
	route := issueDetailPath + issue + "/attachments"
	if note != "" {
		route += "?note_id=" + note
	}
	actual, body, err := f.send(http.MethodGet, route, session, "", nil, false)
	if err != nil || actual != status {
		t.Fatalf("upload preparation status = %d, want %d, body %s, error %v", actual, status, body, err)
	}
	var proof preparedAttachmentUpload
	if status == 200 {
		if err := json.Unmarshal(body, &proof); err != nil {
			t.Fatal(err)
		}
		if proof.NoteID != note || proof.FormToken == "" || proof.SubmissionKey == "" {
			t.Fatalf("invalid prepared proof: %+v", proof)
		}
	}
	return proof
}

func (f attachmentUploadFixture) send(method, route, session, contentType string, body []byte, streaming bool) (int, []byte, error) {
	req, err := http.NewRequest(method, f.https.URL+route, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Host = testAuthority
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	if method == http.MethodPost {
		req.Header.Set("Origin", testOrigin)
		req.Header.Set("Content-Type", contentType)
	}
	if streaming {
		req.ContentLength = -1
	}
	resp, err := f.https.Client().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	return resp.StatusCode, payload, err
}

func uploadTestBody(t *testing.T, proof preparedAttachmentUpload, files []issues.IncomingAttachment, add func(*multipart.Writer)) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, field := range []struct{ name, value string }{{"form_token", proof.FormToken}, {"submission_key", proof.SubmissionKey}, {"note_id", proof.NoteID}} {
		if field.name == "note_id" && field.value == "" {
			continue
		}
		if err := writer.WriteField(field.name, field.value); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range files {
		part, err := writer.CreateFormFile("files", file.Filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(file.Bytes); err != nil {
			t.Fatal(err)
		}
	}
	if add != nil {
		add(writer)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func (f attachmentUploadFixture) assertPost(t *testing.T, issue, session string, data []byte, mediaType string, streaming bool, status int) []byte {
	t.Helper()
	actual, body, err := f.send(http.MethodPost, issueDetailPath+issue+"/attachments", session, mediaType, data, streaming)
	if err != nil || actual != status {
		t.Fatalf("upload status = %d, want %d, body %s, error %v", actual, status, body, err)
	}
	return body
}

func (f attachmentUploadFixture) assertCounts(t *testing.T, files, activity, receipts int) {
	t.Helper()
	var counts [3]int
	err := f.admin.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM issue_attachments),
		(SELECT count(*) FROM issue_attachment_activity), (SELECT count(*) FROM issue_attachment_upload_receipts)`).Scan(&counts[0], &counts[1], &counts[2])
	if err != nil || counts != [3]int{files, activity, receipts} {
		t.Fatalf("upload files/events/receipts = %v, want %v (%v)", counts, [3]int{files, activity, receipts}, err)
	}
}

// SR-338 criterion 378b6eea-ca65-5e7e-bfbb-f1f3a471e595; TestCase dc7e325c-ae37-4362-98d2-d2544e0f9a8f.
func TestAttachmentUploadPostgresPolicyAndLimits(t *testing.T) {
	f := newAttachmentUploadFixture(t)
	proof := f.lookupProof(t, uploadIssueA, "", f.session, 200)
	if proof.Limits.FileBytes != 128 || proof.Limits.Files != 2 {
		t.Fatalf("wrong advertised upload limits: %+v", proof.Limits)
	}
	exact := []issues.IncomingAttachment{{Filename: "exact.txt", Bytes: bytes.Repeat([]byte("a"), 128)}, {Filename: "other.bin", Bytes: make([]byte, 128)}}
	data, encoding := uploadTestBody(t, proof, exact, nil)
	payload := f.assertPost(t, uploadIssueA, f.session, data, encoding, false, 201)
	var receipt issues.AttachmentUploadResult
	if err := json.Unmarshal(payload, &receipt); err != nil || len(receipt.Files) != len(exact) {
		t.Fatalf("receipt = %s (%v)", payload, err)
	}
	for i, file := range receipt.Files {
		var uploader, storedName, storedType string
		var persisted []byte
		if err := f.admin.QueryRow(context.Background(), `SELECT uploader_id,filename,media_type,bytes FROM issue_attachments WHERE id=$1`, file.ID).Scan(&uploader, &storedName, &storedType, &persisted); err != nil || uploader != firstActor || storedName != exact[i].Filename || storedType != []string{"text/plain", "application/octet-stream"}[i] || !bytes.Equal(persisted, exact[i].Bytes) || file.ByteCount != len(exact[i].Bytes) {
			t.Fatalf("stored data for file %d differs: %q %q %q %d bytes (%v)", i, uploader, storedName, storedType, len(persisted), err)
		}
	}
	f.assertCounts(t, 2, 2, 1)

	clean := f.lookupProof(t, uploadIssueA, "", f.session, 200)
	for _, tc := range []struct {
		name   string
		files  []issues.IncomingAttachment
		add    func(*multipart.Writer)
		status int
	}{
		{"too many bytes", []issues.IncomingAttachment{{Filename: "oversized.txt", Bytes: bytes.Repeat([]byte("a"), 129)}}, nil, 413},
		{"too many files", append(append([]issues.IncomingAttachment{}, exact...), issues.IncomingAttachment{Filename: "extra.txt", Bytes: []byte("extra")}), nil, 413},
		{"deny extension case insensitive", []issues.IncomingAttachment{{Filename: "unsafe.SvG", Bytes: []byte("plain")}}, nil, 422},
		{"reject path", []issues.IncomingAttachment{{Filename: "../private.txt", Bytes: []byte("plain")}}, nil, 422},
		{"reject duplicate filename", []issues.IncomingAttachment{{Filename: "dup.txt", Bytes: []byte("one")}, {Filename: "DUP.TXT", Bytes: []byte("two")}}, nil, 422},
		{"reject configured detected mismatch", []issues.IncomingAttachment{{Filename: "image.txt", Bytes: []byte("\x89PNG\r\n\x1a\n")}}, nil, 422},
		{"empty batch", nil, nil, 422},
		{"unknown claimed actor", exact, func(w *multipart.Writer) { _ = w.WriteField("uploader_id", secondActor) }, 400},
		{"duplicate scalar", exact, func(w *multipart.Writer) { _ = w.WriteField("form_token", clean.FormToken) }, 400},
		{"ambiguous disposition filename", nil, func(w *multipart.Writer) {
			part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="dup.txt"; filename="dup.txt"`}})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte("text"))
		}, 400},
		{"oversized scalar", nil, func(w *multipart.Writer) {
			_ = w.WriteField("note_id", strings.Repeat("a", issues.AttachmentUploadScalarBytes/3+1))
		}, 413},
		{"oversized part header", nil, func(w *multipart.Writer) {
			part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="framed.txt"`},
				"Content-Type": {"text/plain; extra=" + strings.Repeat("a", issues.AttachmentUploadPartBytes)}})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte("text"))
		}, 413},
		{"nested multipart", nil, func(w *multipart.Writer) {
			part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="nested.txt"`},
				"Content-Type": {"multipart/mixed; boundary=example"}})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte("text"))
		}, 400},
		{"transfer encoding", nil, func(w *multipart.Writer) {
			part, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="files"; filename="hidden.txt"`}, "Content-Transfer-Encoding": {"base64"}})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write([]byte("aGk="))
		}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, encoding := uploadTestBody(t, clean, tc.files, tc.add)
			f.assertPost(t, uploadIssueA, f.session, data, encoding, false, tc.status)
			f.assertCounts(t, 2, 2, 1)
		})
	}
	data, encoding = uploadTestBody(t, clean, exact, nil)
	oversize := append(data, bytes.Repeat([]byte("x"), int(clean.Limits.BodyBytes)-len(data)+1)...)
	f.assertPost(t, uploadIssueA, f.session, oversize, encoding, false, 413)
	f.assertPost(t, uploadIssueA, f.session, oversize, encoding, true, 413)
	f.assertCounts(t, 2, 2, 1)

	f.lookupProof(t, uploadIssueA, uploadNote, f.otherSession, 404)
	f.lookupProof(t, uploadIssueB, uploadNote, f.session, 404)
	f.lookupProof(t, workspaceFixtureID(999), "", f.session, 404)
	noteProof := f.lookupProof(t, uploadIssueA, uploadNote, f.session, 200)
	noteData, noteEncoding := uploadTestBody(t, noteProof, []issues.IncomingAttachment{{Filename: "note.txt", Bytes: []byte("Valid private note file")}}, nil)
	f.assertPost(t, uploadIssueA, f.session, noteData, noteEncoding, false, 201)
	f.assertCounts(t, 3, 3, 2)
	f.assertActivityVisibility(t, f.session, 3, 1)
	f.assertActivityVisibility(t, f.otherSession, 2, 0)
	f.exec(t, `UPDATE issue_notes SET visibility='public' WHERE id=$1`, uploadNote)
	f.assertActivityVisibility(t, f.otherSession, 3, 1)
	f.lookupProof(t, uploadIssueA, uploadNote, f.otherSession, 403)
	f.exec(t, `UPDATE issue_notes SET visibility='private' WHERE id=$1`, uploadNote)
	f.assertActivityVisibility(t, f.otherSession, 2, 0)

	f.exec(t, `UPDATE issue_attachment_upload_policies SET upload_threshold=70, allow_reporter=false WHERE project_id=$1`, publicProject)
	f.lookupProof(t, uploadIssueA, "", f.otherSession, 403)
	f.exec(t, `UPDATE project_members SET role_level=25 WHERE project_id=$1 AND actor_id=$2`, publicProject, firstActor)
	f.lookupProof(t, uploadIssueA, "", f.session, 403)
	f.exec(t, `UPDATE issue_attachment_upload_policies SET allow_reporter=true WHERE project_id=$1`, publicProject)
	f.lookupProof(t, uploadIssueA, "", f.session, 200)
	f.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, uploadIssueA)
	f.assertPost(t, uploadIssueA, f.session, data, encoding, false, 403)
	f.assertCounts(t, 3, 3, 2)
	t.Run("default and configured media", testAttachmentUploadConfiguredMedia)
	t.Run("authorization withdrawal", testAttachmentUploadAuthorizationGuard)
}

func (f attachmentUploadFixture) assertActivityVisibility(t *testing.T, session string, count, noteEvents int) {
	t.Helper()
	status, body, err := f.send(http.MethodGet, issueDetailPath+uploadIssueA, session, "", nil, false)
	if err != nil || status != 200 {
		t.Fatalf("read detail status = %d, body %s (%v)", status, body, err)
	}
	var detail issues.Details
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	var events int
	for _, event := range detail.History {
		if event.Type == "attachment_uploaded" {
			events++
			if event.Actor != "reporter" || event.OccurredAt == nil || event.OccurredAt.IsZero() {
				t.Fatalf("event did not carry its safe actor and time: %+v", event)
			}
		}
	}
	if events != count {
		t.Fatalf("visible attachment history = %d, want %d", events, count)
	}
	status, body, err = f.send(http.MethodGet, workspacePath+"?project="+publicProject+"&issue="+uploadIssueA, session, "", nil, false)
	if err != nil || status != 200 || strings.Count(string(body), `data-history-type="attachment_uploaded"`) != count ||
		strings.Count(string(body), `data-history-type="attachment_uploaded" data-note-id="`+uploadNote+`"`) != noteEvents {
		t.Fatalf("Inspector did not render the expected attachment activity: %d / %d notes (%v)", status, noteEvents, err)
	}
}

// SR-338 criterion b65d138a-9de7-5c53-8ca3-9445ddc2dc46; TestCase 0c46ff53-4ad5-4c79-8a02-784679f5e449.
func TestAttachmentUploadPostgresAtomicRetries(t *testing.T) {
	f := newAttachmentUploadFixture(t)
	files := []issues.IncomingAttachment{{Filename: "one.txt", Bytes: []byte("one")}, {Filename: "two.txt", Bytes: []byte("two")}}
	failed := f.lookupProof(t, uploadIssueA, uploadNote, f.session, 200)
	data, encoding := uploadTestBody(t, failed, files, nil)
	f.exec(t, "CREATE SEQUENCE fixture_second_upload_fault; GRANT USAGE ON fixture_second_upload_fault TO "+f.role)
	f.exec(t, `CREATE FUNCTION reject_second_upload() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF (SELECT count(*) FROM issue_attachments WHERE issue_id=NEW.issue_id AND note_id=NEW.note_id) = 2 AND
			   (SELECT count(*) FROM issue_attachment_activity WHERE issue_id=NEW.issue_id AND note_id=NEW.note_id) = 1 THEN
				PERFORM nextval('fixture_second_upload_fault');
				RAISE EXCEPTION 'fixture second event fault';
			END IF;
			RETURN NEW;
		END $$;
		CREATE TRIGGER reject_second_upload BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION reject_second_upload();`)
	if body := f.assertPost(t, uploadIssueA, f.session, data, encoding, false, 500); bytes.Contains(body, []byte("fixture second event fault")) {
		t.Fatal("upload error exposed the database failure")
	}
	// A sequence update survives transaction rollback and distinguishes this trigger's
	// second-file failure from unrelated failures that also return a generic 500.
	var faultReached bool
	if err := f.admin.QueryRow(context.Background(), "SELECT is_called AND last_value=1 FROM fixture_second_upload_fault").Scan(&faultReached); err != nil || !faultReached {
		t.Fatalf("the second file activity trigger did not reach its fault: %v", err)
	}
	f.assertCounts(t, 0, 0, 0)
	f.exec(t, `DROP TRIGGER reject_second_upload ON issue_attachment_activity`)

	type activity struct{ issue, note, actor, event string }
	assertActivity := func(want map[activity]int) {
		t.Helper()
		rows, err := f.admin.Query(context.Background(), `SELECT issue_id::text,COALESCE(note_id::text,''),actor_id,event_type
			FROM issue_attachment_activity`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := make(map[activity]int)
		for rows.Next() {
			var row activity
			if err := rows.Scan(&row.issue, &row.note, &row.actor, &row.event); err != nil {
				t.Fatal(err)
			}
			got[row]++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("stored upload activity = %+v, want %+v", got, want)
		}
	}
	noteActivity := activity{uploadIssueA, uploadNote, firstActor, "attachment_uploaded"}

	type outcome struct {
		issue  string
		status int
		body   []byte
		err    error
	}
	concurrent := func(issueA, issueB string, first, second []byte, firstType, secondType string) [2]outcome {
		start := make(chan struct{})
		ready := make(chan outcome, 2)
		for _, request := range []struct {
			issue, contentType string
			body               []byte
		}{{issueA, firstType, first}, {issueB, secondType, second}} {
			go func() {
				<-start
				status, body, err := f.send(http.MethodPost, issueDetailPath+request.issue+"/attachments", f.session, request.contentType, request.body, false)
				ready <- outcome{request.issue, status, body, err}
			}()
		}
		close(start)
		return [2]outcome{<-ready, <-ready}
	}
	identical := concurrent(uploadIssueA, uploadIssueA, data, data, encoding, encoding)
	if identical[0].err != nil || identical[1].err != nil || identical[0].status != 201 || identical[1].status != 201 || !bytes.Equal(identical[0].body, identical[1].body) {
		t.Fatalf("identical retries = %+v", identical)
	}
	f.assertCounts(t, 2, 2, 1)
	assertActivity(map[activity]int{noteActivity: len(files)})
	conflicted, conflictedType := uploadTestBody(t, failed, []issues.IncomingAttachment{{Filename: "one.txt", Bytes: []byte("changed")}}, nil)
	f.assertPost(t, uploadIssueA, f.session, conflicted, conflictedType, false, 409)
	f.assertCounts(t, 2, 2, 1)
	assertActivity(map[activity]int{noteActivity: len(files)})

	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	signed := func(issue string) preparedAttachmentUpload {
		h := f.server.attachmentUpload
		return preparedAttachmentUpload{FormToken: h.sign("form", firstActor, f.session, issue, "", key),
			SubmissionKey: key + "." + h.sign("submission", firstActor, f.session, issue, "", key)}
	}
	first, firstEncoding := uploadTestBody(t, signed(uploadIssueA), files, nil)
	second, secondEncoding := uploadTestBody(t, signed(uploadIssueB), files, nil)
	race := concurrent(uploadIssueA, uploadIssueB, first, second, firstEncoding, secondEncoding)
	statuses := map[int]int{}
	var winningParent string
	for _, outcome := range race {
		if outcome.err != nil {
			t.Fatal(outcome.err)
		}
		statuses[outcome.status]++
		if outcome.status == 201 {
			winningParent = outcome.issue
		}
	}
	if !reflect.DeepEqual(statuses, map[int]int{201: 1, 409: 1}) {
		t.Fatalf("cross-parent results = %v. Want one commit and one conflict", statuses)
	}
	f.assertCounts(t, 4, 4, 2)
	assertActivity(map[activity]int{
		noteActivity: len(files),
		{winningParent, "", firstActor, "attachment_uploaded"}: len(files),
	})
}

type attachmentTestPolicyConnection interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func waitForAttachmentAdvisory(t *testing.T, observer attachmentTestPolicyConnection, applicationName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		var waiting bool
		err := observer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE application_name=$1 AND wait_event_type='Lock' AND wait_event='advisory')`, applicationName).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no guarded PostgreSQL request reached the advisory wait for %q", applicationName)
}

func testAttachmentUploadAuthorizationGuard(t *testing.T) {
	for _, withdrawalFirst := range []bool{true, false} {
		name := "upload commits before withdrawal"
		if withdrawalFirst {
			name = "withdrawal finishes before upload"
		}
		t.Run(name, func(t *testing.T) {
			f := newAttachmentUploadFixture(t)
			proof := f.lookupProof(t, uploadIssueA, "", f.session, 200)
			data, encoding := uploadTestBody(t, proof, []issues.IncomingAttachment{{Filename: "guarded.txt", Bytes: []byte("guarded")}}, nil)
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
			type result struct {
				status int
				body   []byte
				err    error
			}
			startUpload := func() <-chan result {
				outcome := make(chan result, 1)
				go func() {
					status, body, err := f.send(http.MethodPost, issueDetailPath+uploadIssueA+"/attachments", f.session, encoding, data, false)
					outcome <- result{status, body, err}
				}()
				return outcome
			}
			if withdrawalFirst {
				tx, err := operator.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if err := withdraw(tx); err != nil {
					t.Fatal(err)
				}
				pending := startUpload()
				waitForAttachmentAdvisory(t, f.admin, f.schema)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				outcome := <-pending
				if outcome.err != nil || outcome.status != 404 {
					t.Fatalf("guarded request returned %d %s (%v)", outcome.status, outcome.body, outcome.err)
				}
				f.assertCounts(t, 0, 0, 0)
				return
			}

			pauseKey := f.schema + "_pause"
			const pause = "SELECT pg_advisory_lock(hashtextextended($1, 0))"
			const resume = "SELECT pg_advisory_unlock(hashtextextended($1, 0))"
			f.exec(t, pause, pauseKey)
			defer f.admin.Exec(context.Background(), resume, pauseKey)
			f.exec(t, `CREATE FUNCTION pause_attachment_event() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN PERFORM pg_advisory_xact_lock(hashtextextended(TG_TABLE_SCHEMA || '_pause', 0)); RETURN NEW; END $$;
				CREATE TRIGGER pause_attachment_event BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION pause_attachment_event();`)
			pending := startUpload()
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
			f.exec(t, resume, pauseKey)
			outcome := <-pending
			if outcome.err != nil || outcome.status != 201 {
				t.Fatalf("guarded request returned %d %s (%v)", outcome.status, outcome.body, outcome.err)
			}
			if err := <-withdrawal; err != nil {
				t.Fatal(err)
			}
			f.assertPost(t, uploadIssueA, f.session, data, encoding, false, 404)
			f.assertCounts(t, 1, 1, 1)
		})
	}
}

func testAttachmentUploadConfiguredMedia(t *testing.T) {
	f := newAttachmentUploadFixture(t)
	f.exec(t, `DELETE FROM issue_attachment_upload_policies WHERE project_id=$1`, publicProject)
	proof := f.lookupProof(t, uploadIssueA, "", f.session, 200)
	if proof.Limits.FileBytes != 5*1024*1024 || proof.Limits.Files != 10 {
		t.Fatalf("default policy: %+v", proof.Limits)
	}
	data, encoding := uploadTestBody(t, proof, []issues.IncomingAttachment{
		{Filename: "control.txt", Bytes: []byte("text")},
		{Filename: "control.png", Bytes: []byte("\x89PNG\r\n\x1a\n")},
	}, nil)
	var result issues.AttachmentUploadResult
	if payload := f.assertPost(t, uploadIssueA, f.session, data, encoding, false, 201); json.Unmarshal(payload, &result) != nil || len(result.Files) != 2 || result.Files[0].MediaType != "text/plain" || result.Files[1].MediaType != "image/png" {
		t.Fatalf("default media result: %s", payload)
	}
	f.exec(t, `INSERT INTO issue_attachment_upload_policies (project_id,allowed_extensions,denied_extensions,media_types)
		VALUES ($1,ARRAY['txt','png'],ARRAY['png','svg'],'{"txt":"text/plain"}')`, publicProject)
	proof = f.lookupProof(t, uploadIssueB, "", f.session, 200)
	data, encoding = uploadTestBody(t, proof, []issues.IncomingAttachment{{Filename: "control.PNG", Bytes: []byte("\x89PNG\r\n\x1a\n")}}, nil)
	f.assertPost(t, uploadIssueB, f.session, data, encoding, false, 422)
	data, encoding = uploadTestBody(t, proof, []issues.IncomingAttachment{{Filename: "control.bin", Bytes: []byte("text")}}, nil)
	f.assertPost(t, uploadIssueB, f.session, data, encoding, false, 422)
	data, encoding = uploadTestBody(t, proof, []issues.IncomingAttachment{{Filename: "control.txt", Bytes: []byte("text")}}, nil)
	f.assertPost(t, uploadIssueB, f.session, data, encoding, false, 201)
	f.exec(t, `UPDATE issue_attachment_upload_policies SET media_types='{"txt":"text/plain; charset=utf-8"}' WHERE project_id=$1`, publicProject)
	f.lookupProof(t, uploadIssueA, "", f.session, 500)
	f.assertCounts(t, 3, 3, 2)
}
