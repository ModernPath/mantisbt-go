package web

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	reportstore "mantisbtmodern.local/pilot/internal/issues/postgres"
)

type reportingDB struct {
	admin  *pgx.Conn
	schema string
	role   string
	store  *reportstore.Store
	pool   *pgxpool.Pool
}

func openReportingDB(t *testing.T) *reportingDB {
	t.Helper()
	return openReportingDBWithMigrationSetup(t, nil)
}

func openReportingDBWithMigrationSetup(t *testing.T, beforeMigration func(*reportingDB, string)) *reportingDB {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("set MANTIS_PILOT_PG_DSN to an isolated PostgreSQL 16 fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	switch cfg.ConnConfig.Host {
	case "127.0.0.1", "localhost", "::1":
	default:
		t.Fatal("PostgreSQL fixture must be on loopback")
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	db := &reportingDB{admin: admin, schema: fmt.Sprintf("report_%x", suffix), role: fmt.Sprintf("report_app_%x", suffix)}
	db.exec(t, "CREATE ROLE "+db.role+" NOLOGIN")
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP ROLE "+db.role) })
	db.exec(t, "CREATE SCHEMA "+db.schema)
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+db.schema+" CASCADE") })
	db.exec(t, "SET search_path TO "+db.schema)
	files, err := filepath.Glob("../../../migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("find fixture migrations: %v", err)
	}
	for _, filename := range files {
		if beforeMigration != nil {
			beforeMigration(db, filepath.Base(filename))
		}
		migration, err := os.ReadFile(filename)
		if err != nil {
			t.Fatal(err)
		}
		db.exec(t, string(migration))
	}
	db.exec(t, "GRANT USAGE ON SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	db.exec(t, "REVOKE SELECT ON issue_note_revisions FROM "+db.role)
	db.exec(t, "REVOKE SELECT ON issue_attachment_source_aliases FROM "+db.role)
	db.exec(t, "REVOKE SELECT ON issue_relationship_import_rows, issue_relationship_quarantine FROM "+db.role)
	db.exec(t, "REVOKE SELECT ON issue_changes, issue_change_fields, issue_field_revisions, issue_lifecycle_events FROM "+db.role)
	db.exec(t, "GRANT INSERT ON issues, issue_history, issue_submission_receipts TO "+db.role)
	db.exec(t, "GRANT USAGE ON ALL SEQUENCES IN SCHEMA "+db.schema+" TO "+db.role)
	cfg.ConnConfig.RuntimeParams["search_path"] = db.schema
	cfg.ConnConfig.RuntimeParams["application_name"] = db.schema
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+db.role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db.pool = pool
	db.store = reportstore.New(pool)
	return db
}

func (db *reportingDB) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args = append([]any{pgx.QueryExecModeSimpleProtocol}, args...)
	if _, err := db.admin.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func (db *reportingDB) counts(t *testing.T, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, table := range []string{"issues", "issue_history", "issue_submission_receipts"} {
		var n int
		if err := db.admin.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Fatalf("%s contains %d rows, want %d", table, n, want)
		}
	}
}

func reportDBServer(t *testing.T, db *reportingDB) (*Server, string) {
	t.Helper()
	server, session, projects, _ := reportFixture(t)
	if err := server.AttachReporting(issues.NewReporting(projects, db.store)); err != nil {
		t.Fatal(err)
	}
	return server, session
}

// SR-322-0 criterion 882e8768-d108-4856-bb2e-6649036c5e42; TestCase 7854b937-3ef6-44c4-9da2-064624d2f17e.
func TestReportPostgresPersistsIssueAndHistory(t *testing.T) {
	db := openReportingDB(t)
	server, session := reportDBServer(t, db)
	form, _ := getReportForm(t, server, session)
	response := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("report returned %d; want 303", response.Code)
	}
	db.counts(t, 1)
	var id, project, category, actor, summary, description, steps, extra, status, resolution, visibility, historyActor, event string
	var assignee *string
	err := db.admin.QueryRow(context.Background(), `
		SELECT i.id::text, i.project_id::text, i.category_id::text, i.reporter_id, i.summary, i.description, i.steps,
			i.additional_information, i.status, i.resolution, i.visibility, i.assignee_id, h.actor_id, h.event_type
		FROM issues i JOIN issue_history h ON i.id=h.issue_id JOIN issue_submission_receipts r ON i.id=r.issue_id
	`).Scan(&id, &project, &category, &actor, &summary, &description, &steps, &extra, &status, &resolution, &visibility, &assignee, &historyActor, &event)
	if err != nil {
		t.Fatal(err)
	}
	expectResponse(t, response, http.StatusSeeOther, "/workspace?project="+pilotProject+"&issue="+id)
	if project != pilotProject || category != pilotCategory || actor != "actor-fixture-1" || historyActor != actor ||
		summary != "Pilot issue" || description != "Example\r\nmultiline" || steps != "" || extra != "" ||
		status != "new" || resolution != "open" || visibility != "public" || assignee != nil || event != "issue_created" {
		t.Fatal("stored issue, history and initial fields did not match the authorized form")
	}
}

// SR-322-0 criterion 5591a386-5e3a-4e17-a1db-6ead0d9c77bd; TestCase 710adf54-4790-4591-a688-072abd429cf7.
func TestReportPostgresRollsBackOnHistoryFailure(t *testing.T) {
	db := openReportingDB(t)
	server, session := reportDBServer(t, db)
	form, _ := getReportForm(t, server, session)
	db.exec(t, "CREATE SEQUENCE fixture_history_calls")
	db.exec(t, "GRANT USAGE ON SEQUENCE fixture_history_calls TO "+db.role)
	db.exec(t, `CREATE FUNCTION refuse_fixture_history() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM nextval('fixture_history_calls');
			RAISE EXCEPTION 'fixture_history_failure';
		END;
	$$;`)
	db.exec(t, "CREATE TRIGGER refuse_history BEFORE INSERT ON issue_history FOR EACH ROW EXECUTE FUNCTION refuse_fixture_history()")
	response := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	expectResponse(t, response, http.StatusInternalServerError, "")
	if !strings.Contains(response.Body.String(), "issue_save_failed") || strings.Contains(response.Body.String(), "fixture_history_failure") {
		t.Fatal("report error did not hide database details")
	}
	var reached bool
	if err := db.admin.QueryRow(context.Background(), "SELECT is_called FROM fixture_history_calls").Scan(&reached); err != nil || !reached {
		t.Fatal("the failing history write was not reached")
	}
	db.counts(t, 0)
	db.exec(t, "DROP TRIGGER refuse_history ON issue_history")
	retry := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	if retry.Code != http.StatusSeeOther {
		t.Fatalf("retry returned %d; want 303", retry.Code)
	}
	db.counts(t, 1)
}

// SR-322-0 criterion 2d6f32d6-3ac0-4ea3-a105-ad2729b3bea8; TestCase 58e591c6-5328-4ddf-856b-e64b088a6a1d.
func TestReportPostgresSerializesIdenticalRetries(t *testing.T) {
	db := openReportingDB(t)
	server, session := reportDBServer(t, db)
	form, _ := getReportForm(t, server, session)
	db.exec(t, `CREATE FUNCTION pause_fixture_issue() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(109938);
			RETURN NEW;
		END;
	$$;`)
	db.exec(t, "CREATE TRIGGER pause_issue BEFORE INSERT ON issues FOR EACH ROW EXECUTE FUNCTION pause_fixture_issue()")
	db.exec(t, "SELECT pg_advisory_lock(109938)")
	locked := true
	defer func() {
		if locked {
			_, _ = db.admin.Exec(context.Background(), "SELECT pg_advisory_unlock(109938)")
		}
	}()
	type result struct {
		code     int
		location string
	}
	results := make(chan result, 2)
	body := form.Encode()
	request := func(ctx context.Context, resultSink chan<- result) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		w := visit(server, http.MethodPost, "/workspace/issues", body, session, func(r *http.Request) {
			*r = *r.WithContext(ctx)
		})
		resultSink <- result{w.Code, w.Header().Get("Location")}
	}
	waiters := func(expected int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var n int
			err := db.admin.QueryRow(context.Background(), `
				SELECT count(*) FROM pg_locks l
				JOIN pg_stat_activity a ON l.pid=a.pid
				WHERE l.locktype='advisory' AND NOT l.granted AND a.application_name=$1
			`, db.schema).Scan(&n)
			if err != nil {
				t.Fatal(err)
			}
			if n >= expected {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("fixture did not observe %d advisory waiters", expected)
	}
	go request(context.Background(), results)
	waiters(1)
	go request(context.Background(), results)
	waiters(2)
	cancelledResults := make(chan result, 1)
	cancelledContext, cancelWaiter := context.WithCancel(context.Background())
	defer cancelWaiter()
	go request(cancelledContext, cancelledResults)
	waiters(3)
	cancelWaiter()
	select {
	case received := <-cancelledResults:
		if received.code != http.StatusInternalServerError || received.location != "" {
			t.Fatal("cancelled report wait returned a committed issue")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled report did not exit while the issue lock remained held")
	}
	db.counts(t, 0)
	db.exec(t, "SELECT pg_advisory_unlock(109938)")
	locked = false
	var location string
	for range 2 {
		select {
		case received := <-results:
			if received.code != http.StatusSeeOther || received.location == "" || (location != "" && location != received.location) {
				t.Fatal("overlapping identical submissions did not share the committed redirect")
			}
			location = received.location
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for an overlapping report")
		}
	}
	db.counts(t, 1)
	expectResponse(t, visit(server, http.MethodPost, "/workspace/issues", body, session, nil), http.StatusSeeOther, location)
	form.Set("summary", "Changed content")
	conflict := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	expectResponse(t, conflict, http.StatusConflict, "")
	if !strings.Contains(conflict.Body.String(), "submission_conflict") {
		t.Fatal("missing submission conflict code")
	}
	form.Set("summary", "")
	invalid := visit(server, http.MethodPost, "/workspace/issues", form.Encode(), session, nil)
	expectResponse(t, invalid, http.StatusUnprocessableEntity, "")
	if !strings.Contains(invalid.Body.String(), "summary_invalid") {
		t.Fatal("validation did not precede receipt lookup")
	}
	db.counts(t, 1)
}
