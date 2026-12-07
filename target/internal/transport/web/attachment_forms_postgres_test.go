package web

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestNoteAttachmentRefusalPreservesPrivateIntentAfterWithdrawal(t *testing.T) {
	view := struct {
		Form                     noteCreateForm
		ReturnURL, Code, Message string
	}{
		Form:    noteCreateForm{Body: "Private draft", Visibility: "private"},
		Message: "One or more attachments are not allowed.",
	}
	var response bytes.Buffer
	if err := noteAttachmentRefusal.Execute(&response, view); err != nil {
		t.Fatal(err)
	}
	html := response.String()
	if !strings.Contains(html, "Private draft") ||
		!strings.Contains(html, `name="visibility" required`) ||
		!strings.Contains(html, `<option value="" disabled selected>Private visibility is unavailable. Choose a visibility.</option>`) ||
		strings.Contains(html, `<option value="public" selected>`) {
		t.Fatal("the recovery form did not preserve the draft and require an explicit choice after private access was withdrawn")
	}
}

type noteAttachmentFormFixture struct {
	queueDB
	issue  string
	server *httptest.Server
}

func newNoteAttachmentFormFixture(t *testing.T) noteAttachmentFormFixture {
	t.Helper()
	db, issue := noteFixture(t)
	db.exec(t, "GRANT INSERT ON issue_attachments, issue_attachment_activity TO "+db.role)
	db.exec(t, `INSERT INTO issue_attachment_upload_policies (project_id,max_file_bytes,max_files) VALUES ($1,128,2)`, pilotProject)
	server := httptest.NewTLSServer(db.server)
	t.Cleanup(server.Close)
	server.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return noteAttachmentFormFixture{queueDB: db, issue: issue, server: server}
}

type noteAttachmentFormResponse struct {
	status         int
	location, body string
}

func (f noteAttachmentFormFixture) send(ctx context.Context, method, path, encoding string, body io.Reader, change func(*http.Request)) (noteAttachmentFormResponse, error) {
	request, err := http.NewRequestWithContext(ctx, method, f.server.URL+path, body)
	if err != nil {
		return noteAttachmentFormResponse{}, err
	}
	request.Host = testAuthority
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: f.session, Secure: true})
	if method == http.MethodPost {
		request.Header.Set("Origin", testOrigin)
		request.Header.Set("Content-Type", encoding)
	}
	if change != nil {
		change(request)
	}
	response, err := f.server.Client().Do(request)
	if err != nil {
		return noteAttachmentFormResponse{}, err
	}
	defer response.Body.Close()
	reply, err := io.ReadAll(response.Body)
	return noteAttachmentFormResponse{response.StatusCode, response.Header.Get("Location"), string(reply)}, err
}

func (f noteAttachmentFormFixture) path() string {
	return issueDetailPath + f.issue + "/notes"
}

func (f noteAttachmentFormFixture) renderedForm(t *testing.T, body, visibility string, picker bool) url.Values {
	t.Helper()
	requestPath := workspacePath + "?issue=" + f.issue + "&project=" + pilotProject
	response, err := f.send(context.Background(), http.MethodGet, requestPath, "", nil, nil)
	if err != nil || response.status != http.StatusOK {
		t.Fatalf("GET note form = %d (%v): %s", response.status, err, response.body)
	}
	_, tail, found := strings.Cut(response.body, `<form id="note-create-form"`)
	form, _, closed := strings.Cut(tail, "</form>")
	if !found || !closed || !strings.Contains(form, `action="`+f.path()+`"`) {
		t.Fatal("workspace did not render the ordinary note creation form")
	}
	if strings.Contains(form, `name="files"`) != picker || strings.Contains(form, `enctype="multipart/form-data"`) != picker {
		t.Fatalf("note picker controls do not match enabled=%t: %s", picker, form)
	}
	fields := url.Values{"note": {body}, "visibility": {visibility}}
	for _, name := range []string{"form_token", "submission_key"} {
		_, field, present := strings.Cut(form, `name="`+name+`" value="`)
		value, _, ended := strings.Cut(field, `"`)
		if !present || !ended || value == "" {
			t.Fatalf("note form omitted the %s field", name)
		}
		fields.Set(name, value)
	}
	return fields
}

type noteAttachmentFormFile struct {
	name, content string
}

func noteAttachmentMultipart(t *testing.T, fields url.Values, files ...noteAttachmentFormFile) (*bytes.Buffer, string) {
	t.Helper()
	payload := new(bytes.Buffer)
	writer := multipart.NewWriter(payload)
	for name, values := range fields {
		for _, value := range values {
			if err := writer.WriteField(name, value); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, file := range files {
		part, err := writer.CreateFormFile("files", file.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, file.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return payload, writer.FormDataContentType()
}

func (f noteAttachmentFormFixture) post(t *testing.T, body io.Reader, encoding string, change func(*http.Request)) noteAttachmentFormResponse {
	t.Helper()
	response, err := f.send(context.Background(), http.MethodPost, f.path(), encoding, body, change)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func (f noteAttachmentFormFixture) submit(t *testing.T, fields url.Values, files ...noteAttachmentFormFile) noteAttachmentFormResponse {
	t.Helper()
	body, encoding := noteAttachmentMultipart(t, fields, files...)
	return f.post(t, body, encoding, nil)
}

func assertNoteAttachmentFormResponse(t *testing.T, response noteAttachmentFormResponse, status int, code string) {
	t.Helper()
	if response.status != status || (code != "" && !strings.Contains(response.body, code)) ||
		(status == http.StatusSeeOther) != (response.location != "") {
		t.Fatalf("HTTPS note form got %d to %q, want %d with %q: %s", response.status, response.location, status, code, response.body)
	}
}

func (f noteAttachmentFormFixture) artifacts(t *testing.T) string {
	t.Helper()
	var files string
	err := f.admin.QueryRow(context.Background(), `SELECT jsonb_build_array(
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_attachments a WHERE a.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM issue_attachment_activity a WHERE a.issue_id=$1),
		(SELECT jsonb_agg(to_jsonb(r) ORDER BY r.actor_id,r.submission_key)
		 FROM issue_attachment_upload_receipts r WHERE r.issue_id=$1))::text`, f.issue).Scan(&files)
	if err != nil {
		t.Fatal(err)
	}
	return noteState(t, f.queueDB, f.issue) + files
}

func (f noteAttachmentFormFixture) assertUnchanged(t *testing.T, before string) {
	t.Helper()
	if f.artifacts(t) != before {
		t.Fatal("note form changed the issue timestamp, note, attachment, activity or receipt rows")
	}
}

func (f noteAttachmentFormFixture) assertCounts(t *testing.T, notes, files int) {
	t.Helper()
	expected := [6]int{notes, notes, notes, files, files, 0}
	var got [6]int
	err := f.admin.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM issue_notes WHERE issue_id=$1),
		(SELECT count(*) FROM issue_note_activity WHERE issue_id=$1),
		(SELECT count(*) FROM issue_note_receipts WHERE issue_id=$1),
		(SELECT count(*) FROM issue_attachments WHERE issue_id=$1),
		(SELECT count(*) FROM issue_attachment_activity WHERE issue_id=$1),
		(SELECT count(*) FROM issue_attachment_upload_receipts WHERE issue_id=$1)`, f.issue).
		Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5])
	if err != nil || got != expected {
		t.Fatalf("notes, note activities, note receipts, files, file activities, upload receipts = %v (%v), want %v", got, err, expected)
	}
}

func TestAttachmentFormsPostgresNote(t *testing.T) {
	f := newNoteAttachmentFormFixture(t)
	fields := f.renderedForm(t, "Note with a private file", "private", true)
	content := strings.Repeat("x", 128)
	ok := f.submit(t, fields, noteAttachmentFormFile{"evidence.txt", content})
	assertNoteAttachmentFormResponse(t, ok, http.StatusSeeOther, "")
	accepted := f.artifacts(t)
	retry := f.submit(t, fields, noteAttachmentFormFile{"evidence.txt", content})
	assertNoteAttachmentFormResponse(t, retry, http.StatusSeeOther, "")
	if retry.location != ok.location {
		t.Fatalf("identical retry redirected to %q, want %q", retry.location, ok.location)
	}
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, noteAttachmentFormFile{"evidence.txt", strings.Repeat("y", 128)}), http.StatusConflict, "submission_conflict")
	f.assertUnchanged(t, accepted)
	f.assertCounts(t, 1, 1)
	var filename, data, actor string
	err := f.admin.QueryRow(context.Background(), `SELECT file.filename, convert_from(file.bytes,'UTF8'), a.actor_id
		FROM issue_attachments file JOIN issue_notes note ON note.issue_id=file.issue_id AND note.id=file.note_id
		JOIN issue_attachment_activity a ON a.issue_id=note.issue_id AND a.note_id=note.id
		WHERE file.issue_id=$1 AND note.visibility='private' AND a.event_type='attachment_uploaded'`, f.issue).Scan(&filename, &data, &actor)
	if err != nil || filename != "evidence.txt" || data != content || actor != firstActor {
		t.Fatalf("stored note attachment differs from receipt: %q, %q, %q (%v)", filename, data, actor, err)
	}

	invalid := f.renderedForm(t, "Rejected note", "public", true)
	assertNoteAttachmentFormResponse(t, f.submit(t, invalid, noteAttachmentFormFile{"oversize.txt", content + "x"}), http.StatusRequestEntityTooLarge, "attachment_upload_too_large")
	assertNoteAttachmentFormResponse(t, f.submit(t, invalid, noteAttachmentFormFile{"bad.svg", "svg"}), http.StatusUnprocessableEntity, "invalid_attachment")
	payload, encoding := noteAttachmentMultipart(t, invalid, noteAttachmentFormFile{"valid.txt", "abc"})
	forged := f.post(t, payload, encoding, func(request *http.Request) { request.Header.Del("Origin") })
	assertNoteAttachmentFormResponse(t, forged, http.StatusForbidden, "invalid_origin")
	f.assertUnchanged(t, accepted)

	f.exec(t, "CREATE SEQUENCE fixture_note_attachment_activity")
	f.exec(t, "GRANT USAGE ON SEQUENCE fixture_note_attachment_activity TO "+f.role)
	f.exec(t, `CREATE FUNCTION refuse_form_attachment_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('fixture_note_attachment_activity');
			RAISE EXCEPTION 'fixture_activity_failure';
		END;
	$$`)
	f.exec(t, "CREATE TRIGGER refuse_form_attachment_activity BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION refuse_form_attachment_activity()")
	assertNoteAttachmentFormResponse(t, f.submit(t, invalid, noteAttachmentFormFile{"valid.txt", "abc"}), http.StatusInternalServerError, "note_create_failed")
	var reached bool
	if err := f.admin.QueryRow(context.Background(), "SELECT is_called FROM fixture_note_attachment_activity").Scan(&reached); err != nil || !reached {
		t.Fatalf("the failing activity trigger was not reached: %v", err)
	}
	f.assertUnchanged(t, accepted)
	f.exec(t, "DROP TRIGGER refuse_form_attachment_activity ON issue_attachment_activity")
	assertNoteAttachmentFormResponse(t, f.submit(t, invalid, noteAttachmentFormFile{"valid.txt", "abc"}), http.StatusSeeOther, "")
	f.assertCounts(t, 2, 2)
}

func TestAttachmentFormsPostgresNoteEmptyPickerAndRequestLimits(t *testing.T) {
	f := newNoteAttachmentFormFixture(t)
	fields := f.renderedForm(t, "No attachments", "public", true)
	legacy := f.post(t, strings.NewReader(fields.Encode()), "application/x-www-form-urlencoded", nil)
	assertNoteAttachmentFormResponse(t, legacy, http.StatusSeeOther, "")
	saved := f.artifacts(t)
	emptyPicker := noteAttachmentFormFile{}
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, emptyPicker), http.StatusSeeOther, "")
	assertNoteAttachmentFormResponse(t, f.submit(t, fields), http.StatusSeeOther, "")
	f.assertUnchanged(t, saved)
	f.assertCounts(t, 1, 0)

	fresh := f.renderedForm(t, "Fresh empty picker", "public", true)
	assertNoteAttachmentFormResponse(t, f.submit(t, fresh, emptyPicker), http.StatusSeeOther, "")
	saved = f.artifacts(t)
	assertNoteAttachmentFormResponse(t, f.post(t, strings.NewReader(fresh.Encode()), "application/x-www-form-urlencoded", nil), http.StatusSeeOther, "")
	f.assertUnchanged(t, saved)
	f.assertCounts(t, 2, 0)

	rejected := f.renderedForm(t, "Rejected note", "public", true)
	for _, test := range []struct {
		name  string
		files []noteAttachmentFormFile
	}{
		{"nonempty nameless file", []noteAttachmentFormFile{{content: "unexpected"}}},
		{"repeated placeholders", []noteAttachmentFormFile{{}, {}}},
		{"placeholder followed by file", []noteAttachmentFormFile{{}, {"real.txt", "data"}}},
		{"file followed by placeholder", []noteAttachmentFormFile{{"real.txt", "data"}, {}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertNoteAttachmentFormResponse(t, f.submit(t, rejected, test.files...), http.StatusBadRequest, "invalid_note_form")
			f.assertUnchanged(t, saved)
		})
	}
	t.Run("oversized scalar with an empty picker", func(t *testing.T) {
		rejected.Set("note", strings.Repeat("x", int(maxNoteFormBytes)+1))
		assertNoteAttachmentFormResponse(t, f.submit(t, rejected, emptyPicker), http.StatusRequestEntityTooLarge, "invalid_note_form")
		f.assertUnchanged(t, saved)
	})
	t.Run("oversized streaming multipart envelope with an empty picker", func(t *testing.T) {
		rejected.Set("note", "note-body-size-marker")
		short, encoding := noteAttachmentMultipart(t, rejected, emptyPicker)
		head, tail, found := strings.Cut(short.String(), "note-body-size-marker")
		if !found {
			t.Fatal("multipart test did not preserve the note body marker")
		}
		filler := strings.Repeat("x", 1<<20)
		body := []io.Reader{strings.NewReader(head)}
		for range 64 {
			body = append(body, strings.NewReader(filler))
		}
		body = append(body, strings.NewReader(tail))
		assertNoteAttachmentFormResponse(t, f.post(t, io.MultiReader(body...), encoding, nil), http.StatusRequestEntityTooLarge, "invalid_note_form")
		f.assertUnchanged(t, saved)
	})
}

func TestAttachmentFormsPostgresNoteCurrentPolicyBeforeReceipt(t *testing.T) {
	f := newNoteAttachmentFormFixture(t)
	fields := f.renderedForm(t, "Already submitted", "public", true)
	fresh := f.renderedForm(t, "New submission", "public", true)
	file := noteAttachmentFormFile{"allowed.txt", "attachment bytes"}
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, file), http.StatusSeeOther, "")
	before := f.artifacts(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	operator, err := pgx.Connect(ctx, os.Getenv("MANTIS_PILOT_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close(context.Background())
	tx, err := operator.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SET LOCAL search_path TO "+pgx.Identifier{f.schema}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE issue_attachment_upload_policies SET enabled=false WHERE project_id=$1`, pilotProject); err != nil {
		t.Fatal(err)
	}

	type outcome struct {
		response noteAttachmentFormResponse
		err      error
	}
	wait := make(chan outcome, 1)
	payload, encoding := noteAttachmentMultipart(t, fields, file)
	go func() {
		response, err := f.send(ctx, http.MethodPost, f.path(), encoding, payload, nil)
		wait <- outcome{response, err}
	}()
	waitForAttachmentAdvisory(t, f.admin, f.schema)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := <-wait
	if result.err != nil {
		t.Fatal(result.err)
	}
	assertNoteAttachmentFormResponse(t, result.response, http.StatusForbidden, "attachment_upload_forbidden")
	assertNoteAttachmentFormResponse(t, f.submit(t, fresh, file), http.StatusForbidden, "attachment_upload_forbidden")
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, noteAttachmentFormFile{"changed.svg", "changed"}), http.StatusForbidden, "attachment_upload_forbidden")
	f.renderedForm(t, "Picker disabled", "public", false)
	f.assertUnchanged(t, before)

	// A resolved issue's note permission wins over a simultaneously disabled upload policy.
	f.exec(t, `UPDATE issues SET status='resolved' WHERE id=$1`, f.issue)
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, file), http.StatusForbidden, "note_read_only")
	assertNoteAttachmentFormResponse(t, f.submit(t, fresh, file), http.StatusForbidden, "note_read_only")
	f.assertUnchanged(t, before)

	f.exec(t, `UPDATE issues SET status='new' WHERE id=$1`, f.issue)
	f.exec(t, `UPDATE issue_attachment_upload_policies SET enabled=true WHERE project_id=$1`, pilotProject)
	assertNoteAttachmentFormResponse(t, f.submit(t, fields, file), http.StatusSeeOther, "")
	f.assertUnchanged(t, before)
	assertNoteAttachmentFormResponse(t, f.submit(t, fresh, file), http.StatusSeeOther, "")
	f.assertCounts(t, 2, 2)
}
