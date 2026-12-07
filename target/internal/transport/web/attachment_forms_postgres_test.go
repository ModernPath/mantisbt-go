package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAttachmentFormsPostgresNote(t *testing.T) {
	db, issue := noteFixture(t)
	db.exec(t, "GRANT INSERT ON issue_attachments, issue_attachment_activity TO "+db.role)
	db.exec(t, `INSERT INTO issue_attachment_upload_policies (project_id,max_file_bytes,max_files) VALUES ($1,128,2)`, pilotProject)
	path := issueDetailPath + issue + "/notes"
	post := func(fields url.Values, filename, content string, change func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		var payload bytes.Buffer
		writer := multipart.NewWriter(&payload)
		for name, values := range fields {
			for _, value := range values {
				if err := writer.WriteField(name, value); err != nil {
					t.Fatal(err)
				}
			}
		}
		part, err := writer.CreateFormFile("files", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return postNote(db.server, path, payload.String(), db.session, func(r *http.Request) {
			r.Header.Set("Content-Type", writer.FormDataContentType())
			if change != nil {
				change(r)
			}
		})
	}
	expectCreated := func(response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusSeeOther {
			t.Fatalf("note form returned %d, want 303: %s", response.Code, response.Body.String())
		}
	}
	intact := func(notes, files int) {
		t.Helper()
		var n, f, events int
		err := db.admin.QueryRow(context.Background(), `SELECT
			(SELECT count(*) FROM issue_notes WHERE issue_id=$1),
			(SELECT count(*) FROM issue_attachments WHERE issue_id=$1),
			(SELECT count(*) FROM issue_attachment_activity WHERE issue_id=$1)`, issue).Scan(&n, &f, &events)
		if err != nil || n != notes || f != files || events != files {
			t.Fatalf("notes, attachments, activity = %d, %d, %d (%v); want %d, %d, %d", n, f, events, err, notes, files, files)
		}
	}

	fields := noteForm(t, db, issue, "Note with a private file", "private")
	content := strings.Repeat("x", 128)
	expectCreated(post(fields, "evidence.txt", content, nil))
	expectCreated(post(fields, "evidence.txt", content, nil))
	expectResponse(t, post(fields, "evidence.txt", strings.Repeat("y", 128), nil), 409, "")
	intact(1, 1)
	var filename, data, actor string
	err := db.admin.QueryRow(context.Background(), `SELECT file.filename, convert_from(file.bytes,'UTF8'), a.actor_id
		FROM issue_attachments file JOIN issue_notes note ON note.issue_id=file.issue_id AND note.id=file.note_id
		JOIN issue_attachment_activity a ON a.issue_id=note.issue_id AND a.note_id=note.id
		WHERE file.issue_id=$1 AND note.visibility='private' AND a.event_type='attachment_uploaded'`, issue).Scan(&filename, &data, &actor)
	if err != nil || filename != "evidence.txt" || data != content || actor != firstActor {
		t.Fatalf("stored note attachment differs from receipt: %q, %q, %q (%v)", filename, data, actor, err)
	}

	empty := noteForm(t, db, issue, "No attachments", "public")
	expectCreated(postNote(db.server, path, empty.Encode(), db.session, nil))
	expectCreated(post(empty, "", "", nil))
	intact(2, 1)
	invalid := noteForm(t, db, issue, "Rejected note", "public")
	expectResponse(t, post(invalid, "oversize.txt", content+"x", nil), 413, "")
	expectResponse(t, post(invalid, "bad.svg", "svg", nil), 422, "")
	expectResponse(t, post(invalid, "valid.txt", "abc", func(r *http.Request) { r.Header.Del("Origin") }), 403, "")
	db.exec(t, `CREATE FUNCTION refuse_form_attachment_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'fixture_activity_failure'; END;
	$$`)
	db.exec(t, "CREATE TRIGGER refuse_form_attachment_activity BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION refuse_form_attachment_activity()")
	expectResponse(t, post(invalid, "valid.txt", "abc", nil), 500, "")
	intact(2, 1)
	db.exec(t, "DROP TRIGGER refuse_form_attachment_activity ON issue_attachment_activity")
	expectCreated(post(invalid, "valid.txt", "abc", nil))
	intact(3, 2)
}
