package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
)

func reportAttachmentFixture(t *testing.T) (*reportingDB, *Server, string, *httptest.Server) {
	t.Helper()
	db, projects := projectDB(t)
	server, session, _ := verifyProjectSessions(t)
	if err := server.AttachReporting(issues.NewReporting(app.ReportingProjects{Reader: projects}, db.store)); err != nil {
		t.Fatal(err)
	}
	db.exec(t, "GRANT INSERT ON issue_attachments, issue_attachment_activity TO "+db.role)
	db.exec(t, `INSERT INTO issue_attachment_upload_policies (project_id,max_file_bytes,max_files,allowed_extensions)
		VALUES ($1,128,2,ARRAY['txt'])`, pilotProject)
	https := httptest.NewTLSServer(server)
	t.Cleanup(https.Close)
	https.Client().CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return db, server, session, https
}

func TestReportAttachmentFormPersistsThroughHTTPS(t *testing.T) {
	db, server, session, https := reportAttachmentFixture(t)
	form, page := getReportForm(t, server, session)
	for _, control := range []string{`enctype="multipart/form-data"`, `Attach files <input name="files" type="file"`,
		`data-max-file-bytes="128"`, `data-max-files="2"`, `accept=".txt"`} {
		if !strings.Contains(page, control) {
			t.Fatalf("report form omitted picker control %q", control)
		}
	}
	contents := strings.Repeat("x", 128)
	post := func(contents string) (int, string, string) {
		t.Helper()
		return postReportAttachmentForm(t, https, session, form, "approved.txt", contents, nil)
	}

	status, location, body := post(contents)
	if status != http.StatusSeeOther {
		t.Fatalf("valid report with a file got %d, want 303: %s", status, body)
	}
	target, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if target.Path != workspacePath || target.Query().Get("project") != pilotProject || !issues.ValidID(target.Query().Get("issue")) {
		t.Fatalf("invalid issue redirect: %s", location)
	}
	var issue, actor, file, media, event string
	var note *string
	var data []byte
	err = db.admin.QueryRow(context.Background(), `
		SELECT f.issue_id::text, f.note_id::text, f.uploader_id, f.filename, f.media_type, f.bytes, a.event_type
		FROM issue_attachments f JOIN issue_attachment_activity a ON a.issue_id=f.issue_id AND a.actor_id=f.uploader_id
	`).Scan(&issue, &note, &actor, &file, &media, &data, &event)
	if err != nil || issue != target.Query().Get("issue") || note != nil || actor != firstActor ||
		file != "approved.txt" || media != "text/plain" || !bytes.Equal(data, []byte(contents)) || event != "attachment_uploaded" {
		t.Fatalf("attachment persistence disagrees with report: %q %q %q %q %q %q %v", issue, actor, file, media, data, event, err)
	}
	if status, retried, _ := post(contents); status != http.StatusSeeOther || retried != location {
		t.Fatalf("identical report retry got %d to %q, want 303 to %q", status, retried, location)
	}
	if status, _, _ := post(strings.Repeat("y", 128)); status != http.StatusConflict {
		t.Fatalf("changed file under the same token returned %d, want 409", status)
	}
	assertReportAttachmentCounts(t, db, 1, 1)
}

func TestReportAttachmentFormRefusalsAndRollbackThroughHTTPS(t *testing.T) {
	db, server, session, https := reportAttachmentFixture(t)
	form, _ := getReportForm(t, server, session)
	for _, scenario := range []struct {
		name, filename, contents string
		change                   func(*http.Request)
		status                   int
		code                     string
	}{
		{"disallowed type", "refused.svg", "test", nil, http.StatusUnprocessableEntity, "invalid_attachments"},
		{"too large", "refused.txt", strings.Repeat("x", 129), nil, http.StatusRequestEntityTooLarge, "attachments_too_large"},
		{"forged origin", "refused.txt", "test", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden, "invalid_origin"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			status, location, response := postReportAttachmentForm(t, https, session, form, scenario.filename, scenario.contents, scenario.change)
			if status != scenario.status || location != "" || !strings.Contains(response, scenario.code) {
				t.Fatalf("refusal returned %d to %q: %s", status, location, response)
			}
			if scenario.change == nil && (!strings.Contains(response, form.Get("summary")) || !strings.Contains(response, form.Get("submission_key"))) {
				t.Fatal("file refusal lost the filled parent form")
			}
			assertReportAttachmentCounts(t, db, 0, 0)
		})
	}

	token := form.Get("form_token")
	form.Set("form_token", "forged-token")
	status, _, body := postReportAttachmentForm(t, https, session, form, "approved.txt", "test", nil)
	if status != http.StatusForbidden || !strings.Contains(body, "invalid_form_token") {
		t.Fatalf("forged token returned %d: %s", status, body)
	}
	form.Set("form_token", token)
	db.exec(t, `UPDATE issue_attachment_upload_policies SET enabled=false WHERE project_id=$1`, pilotProject)
	_, page := getReportForm(t, server, session)
	if strings.Contains(page, `name="files"`) {
		t.Fatal("disabled attachment policy still advertised a picker")
	}
	status, _, body = postReportAttachmentForm(t, https, session, form, "approved.txt", "test", nil)
	if status != http.StatusForbidden || !strings.Contains(body, "attachments_forbidden") {
		t.Fatalf("policy revoked after display returned %d: %s", status, body)
	}
	assertReportAttachmentCounts(t, db, 0, 0)
	db.exec(t, `UPDATE issue_attachment_upload_policies SET enabled=true,max_file_bytes=65000000,max_files=1 WHERE project_id=$1`, pilotProject)
	_, page = getReportForm(t, server, session)
	if strings.Contains(page, `name="files"`) {
		t.Fatal("picker advertised an upload profile too large for the report request budget")
	}
	db.exec(t, `UPDATE issue_attachment_upload_policies SET max_file_bytes=128,max_files=2 WHERE project_id=$1`, pilotProject)
	db.exec(t, "CREATE SEQUENCE fixture_report_attachment_guard")
	db.exec(t, "GRANT USAGE ON SEQUENCE fixture_report_attachment_guard TO "+db.role)
	db.exec(t, `CREATE FUNCTION refuse_report_attachment_activity() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('fixture_report_attachment_guard');
			RAISE EXCEPTION 'fixture_report_attachment_failure';
		END;
	$$`)
	db.exec(t, "CREATE TRIGGER refuse_report_attachment BEFORE INSERT ON issue_attachment_activity FOR EACH ROW EXECUTE FUNCTION refuse_report_attachment_activity()")
	status, _, body = postReportAttachmentForm(t, https, session, form, "approved.txt", "test", nil)
	if status != http.StatusInternalServerError || strings.Contains(body, "fixture_report_attachment_failure") {
		t.Fatalf("activity fault returned %d: %s", status, body)
	}
	var reached bool
	if err := db.admin.QueryRow(context.Background(), "SELECT is_called FROM fixture_report_attachment_guard").Scan(&reached); err != nil || !reached {
		t.Fatalf("the failing activity trigger was not reached: %v", err)
	}
	assertReportAttachmentCounts(t, db, 0, 0)
	db.exec(t, "DROP TRIGGER refuse_report_attachment ON issue_attachment_activity")
	status, _, body = postReportAttachmentForm(t, https, session, form, "approved.txt", "test", nil)
	if status != http.StatusSeeOther {
		t.Fatalf("retry after rollback returned %d: %s", status, body)
	}
	assertReportAttachmentCounts(t, db, 1, 1)
}

func TestReportAttachmentEmptyPickerUsesLegacyReceipt(t *testing.T) {
	db, server, session, https := reportAttachmentFixture(t)
	form, _ := getReportForm(t, server, session)
	legacy := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	location := legacy.Header().Get("Location")
	if legacy.Code != http.StatusSeeOther || location == "" {
		t.Fatalf("legacy URL-encoded POST returned %d: %s", legacy.Code, legacy.Body.String())
	}
	fields := struct{ Project, Category, Summary, Description, Steps, Additional string }{
		form.Get("project"), form.Get("category"), form.Get("summary"), form.Get("description"), form.Get("steps"), form.Get("additional"),
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	legacyFingerprint := sha256.Sum256(encoded)
	var stored string
	if err := db.admin.QueryRow(context.Background(), "SELECT encode(fingerprint,'hex') FROM issue_submission_receipts").Scan(&stored); err != nil ||
		stored != hex.EncodeToString(legacyFingerprint[:]) {
		t.Fatalf("no-file fingerprint changed: %q, %v", stored, err)
	}
	status, got, body := postReportAttachmentForm(t, https, session, form, "", "", nil)
	if status != http.StatusSeeOther || got != location {
		t.Fatalf("multipart empty picker returned %d to %q, want prior receipt: %s", status, got, body)
	}
	status, _, body = postReportAttachmentForm(t, https, session, form, "", "unexpected empty-picker bytes", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("nonempty placeholder returned %d: %s", status, body)
	}
	form.Set("description", strings.Repeat("x", maxReportBytes+1))
	status, _, body = postReportAttachmentForm(t, https, session, form, "", "", nil)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized no-file fields returned %d: %s", status, body)
	}
	assertReportAttachmentCounts(t, db, 1, 0)
}

func assertReportAttachmentCounts(t *testing.T, db *reportingDB, reports, attachments int) {
	t.Helper()
	db.counts(t, reports)
	var files, activities, uploadReceipts int
	if err := db.admin.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM issue_attachments),
		(SELECT count(*) FROM issue_attachment_activity),
		(SELECT count(*) FROM issue_attachment_upload_receipts)`).Scan(&files, &activities, &uploadReceipts); err != nil ||
		files != attachments || activities != attachments || uploadReceipts != 0 {
		t.Fatalf("report transaction left attachments=%d, activities=%d, upload receipts=%d (%v)", files, activities, uploadReceipts, err)
	}
}

func postReportAttachmentForm(t *testing.T, https *httptest.Server, session string, form url.Values, filename, contents string, change func(*http.Request)) (int, string, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for name, values := range form {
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
	if _, err := io.WriteString(part, contents); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, https.URL+"/workspace/issues", &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = testAuthority
	request.Header.Set("Origin", testOrigin)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	if change != nil {
		change(request)
	}
	response, err := https.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reply, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header.Get("Location"), string(reply)
}
