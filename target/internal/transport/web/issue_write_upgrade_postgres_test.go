package web

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	"mantisbtmodern.local/pilot/internal/operations"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/migrations"
)

// Epic 942 W5. A restricted schema owner applies the production migration
// package. A different login drives reporting and editing through Issues.
func TestIssueWritePostgresUpgradePreservesVersionAndProvenance(t *testing.T) {
	for _, install := range []struct {
		name     string
		upgraded bool
	}{
		{"fresh", false},
		{"populated upgrade", true},
	} {
		t.Run(install.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			owner, runtimeDSN := migrateIssueWriteFixture(t, ctx, install.upgraded)
			runtime, err := pgxpool.New(ctx, runtimeDSN)
			if err != nil {
				t.Fatal(err)
			}
			defer runtime.Close()
			server, _, _ := verifyProjectSessions(t)
			projectReader := projectpostgres.New(runtime)
			reader := issuepostgres.NewIssueReader(runtime, projectReader, app.IssueProfiles{Identity: server.sessions})

			beforeText := "New native body with known provenance"
			expectedVersion := ""
			issueID := workspaceFixtureID(902)
			expectedProvenance := "original"
			expectedPreEditEvents := 1
			if install.upgraded {
				beforeText = "Imported pre-Go body with unknown provenance"
				expectedVersion = "release-1.6"
				expectedProvenance = "earliest_available"
				expectedPreEditEvents = 0
			} else {
				reports := issues.NewReporting(app.ReportingProjects{Reader: projectReader}, issuepostgres.New(runtime))
				var invalid []issues.FieldError
				issueID, _, invalid, err = reports.Submit(ctx, firstActor, "w5-native-creation", issues.Report{
					Project: pilotProject, Category: pilotCategory, Summary: "W5 native issue", Description: beforeText,
				})
				if err != nil || len(invalid) != 0 {
					t.Fatalf("native report = %q, invalid=%v, err=%v", issueID, invalid, err)
				}
			}

			var createdAt time.Time
			if err := owner.QueryRow(ctx, `SELECT created_at FROM issues WHERE id=$1`, issueID).Scan(&createdAt); err != nil {
				t.Fatal(err)
			}
			assertIssueUpgradeState(t, ctx, owner, issueID, 1, expectedVersion, beforeText, expectedPreEditEvents, 0, 0)
			editedText := "Changed body by a separate actor"
			result, err := reader.EditIssue(ctx, secondActor, issues.IssueEditDraft{IssueID: issueID, Revision: 1, Description: &editedText})
			if err != nil || result.Revision != 2 {
				t.Fatalf("edit after %s = %+v, %v", install.name, result, err)
			}
			assertIssueUpgradeState(t, ctx, owner, issueID, 2, expectedVersion, editedText, expectedPreEditEvents+1, 1, 2)

			var body, provenance string
			var actor *string
			var occurredAt *time.Time
			const fieldHistory = `SELECT body, provenance, actor_id, occurred_at FROM issue_field_revisions
				WHERE issue_id=$1 AND field_key='description' AND version=$2`
			if err := owner.QueryRow(ctx, fieldHistory, issueID, 1).Scan(&body, &provenance, &actor, &occurredAt); err != nil {
				t.Fatal(err)
			}
			if body != beforeText || provenance != expectedProvenance {
				t.Fatalf("earlier body/provenance = %q/%q; want %q/%q", body, provenance, beforeText, expectedProvenance)
			}
			if install.upgraded {
				if actor != nil || occurredAt != nil {
					t.Fatalf("unproven imported attribution = %v/%v", actor, occurredAt)
				}
			} else if actor == nil || *actor != firstActor || occurredAt == nil || !occurredAt.Equal(createdAt) {
				t.Fatalf("original body attribution = %v/%v; want original reporter at %v", actor, occurredAt, createdAt)
			}
			if err := owner.QueryRow(ctx, fieldHistory, issueID, 2).Scan(&body, &provenance, &actor, &occurredAt); err != nil {
				t.Fatal(err)
			}
			if body != editedText || provenance != "edit" || actor == nil || *actor != secondActor || occurredAt == nil {
				t.Fatalf("edited body/provenance/attribution = %q/%q/%v/%v", body, provenance, actor, occurredAt)
			}
			for _, query := range []string{"SELECT body FROM issue_field_revisions", "SELECT previous_value FROM issue_change_fields", "SELECT id FROM issue_changes"} {
				_, err := runtime.Exec(ctx, query)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
					t.Fatalf("direct runtime access %q = %v; want permission denied", query, err)
				}
			}
		})
	}
}

func migrateIssueWriteFixture(t *testing.T, ctx context.Context, upgraded bool) (*pgx.Conn, string) {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN pointing to disposable PostgreSQL 16")
	}
	base, err := url.Parse(dsn)
	if err != nil || (base.Hostname() != "127.0.0.1" && base.Hostname() != "localhost" && base.Hostname() != "::1") {
		t.Fatal("requires a disposable PostgreSQL URL on loopback")
	}
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect to disposable PostgreSQL fixture")
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	var nonce [6]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("w5_%x", nonce)
	ownerName, runtimeName := schema+"_owner", schema+"_runtime"
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	quotedOwner := pgx.Identifier{ownerName}.Sanitize()
	quotedRuntime := pgx.Identifier{runtimeName}.Sanitize()
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+quotedSchema+" CASCADE; DROP ROLE IF EXISTS "+quotedRuntime+"; DROP ROLE IF EXISTS "+quotedOwner)
	})
	for _, stmt := range []string{
		"CREATE ROLE " + quotedOwner + " LOGIN",
		"CREATE ROLE " + quotedRuntime + " LOGIN",
		"CREATE SCHEMA " + quotedSchema + " AUTHORIZATION " + quotedOwner,
	} {
		execIssueUpgradeSQL(t, ctx, admin, stmt)
	}
	query := base.Query()
	query.Set("search_path", schema)
	base.RawQuery = query.Encode()
	base.User = url.User(ownerName)
	ownerDSN := base.String()
	owner, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		t.Fatal("connect as restricted migration owner")
	}
	t.Cleanup(func() { _ = owner.Close(context.Background()) })
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	if upgraded {
		// Recreate the prior release through 0014 with the original checksums.
		// Production migration CLI resumes from this populated ledger.
		execIssueUpgradeSQL(t, ctx, owner, packaged.LedgerSQL)
		for _, step := range packaged.Steps[:14] {
			execIssueUpgradeSQL(t, ctx, owner, step.SQL)
			execIssueUpgradeSQL(t, ctx, owner, `INSERT INTO schema_migrations(version,name,checksum) VALUES ($1,$2,$3)`, step.Version, step.Name, step.Checksum)
		}
		execIssueUpgradeSQL(t, ctx, owner, `INSERT INTO issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,
			status,resolution,visibility,version,legacy_issue_id) VALUES ($1,$2,$3,$4,'Imported issue',
			'Imported pre-Go body with unknown provenance','','','new','open','public','release-1.6',902)`, workspaceFixtureID(902), pilotProject, pilotCategory, firstActor)
	}
	if err := operations.RunMigration(ctx, io.Discard, "apply", ownerDSN, schema); err != nil {
		t.Fatalf("apply packaged migrations: %v", err)
	}
	var currentVersion, count int
	if err := owner.QueryRow(ctx, `SELECT max(version),count(*) FROM schema_migrations`).Scan(&currentVersion, &count); err != nil || currentVersion != len(packaged.Steps) || count != currentVersion {
		t.Fatalf("migration ledger entries = %d of %d, err=%v", count, currentVersion, err)
	}
	execIssueUpgradeSQL(t, ctx, owner, `INSERT INTO projects (id,name,enabled,is_public,initial_status,initial_resolution,initial_visibility)
		VALUES ($1,'Upgrade project',true,true,'new','open','public')`, pilotProject)
	execIssueUpgradeSQL(t, ctx, owner, `INSERT INTO project_categories (id,project_id,name,enabled) VALUES ($1,$2,'Upgrade category',true)`, pilotCategory, pilotProject)
	execIssueUpgradeSQL(t, ctx, owner, `INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($1,$2,55),($1,$3,55)`, pilotProject, firstActor, secondActor)
	for _, grant := range []string{
		"GRANT USAGE ON SCHEMA " + quotedSchema + " TO " + quotedRuntime,
		"GRANT SELECT ON projects,project_members,project_actor_roles,project_issue_read_policies,project_issue_write_policies,project_categories,issue_monitors,issues,issue_submission_receipts TO " + quotedRuntime,
		"GRANT INSERT ON issues,issue_history,issue_submission_receipts TO " + quotedRuntime,
		"GRANT USAGE ON SEQUENCE issue_history_id_seq TO " + quotedRuntime,
		"GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,write_revision,updated_at) ON issues TO " + quotedRuntime,
		"GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO " + quotedRuntime,
	} {
		execIssueUpgradeSQL(t, ctx, owner, grant)
	}
	base.User = url.User(runtimeName)
	return owner, base.String()
}

func execIssueUpgradeSQL(t *testing.T, ctx context.Context, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func assertIssueUpgradeState(t *testing.T, ctx context.Context, owner *pgx.Conn, issueID string, wantRevision int64, wantVersion, wantBody string, wantHistory, wantChanges, wantBodies int) {
	t.Helper()
	var revision int64
	var version, body string
	var events, changes, bodies int
	err := owner.QueryRow(ctx, `SELECT write_revision,version,description,
		(SELECT count(*) FROM issue_history WHERE issue_id=i.id),
		(SELECT count(*) FROM issue_changes WHERE issue_id=i.id),
		(SELECT count(*) FROM issue_field_revisions WHERE issue_id=i.id)
		FROM issues i WHERE id=$1`, issueID).Scan(&revision, &version, &body, &events, &changes, &bodies)
	if err != nil || revision != wantRevision || version != wantVersion || body != wantBody || events != wantHistory || changes != wantChanges || bodies != wantBodies {
		t.Fatalf("issue state = revision %d product version %q description %q events %d changes %d bodies %d err=%v", revision, version, body, events, changes, bodies, err)
	}
}
