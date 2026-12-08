package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mantisbtmodern.local/pilot/migrations"
)

func relationshipUpgradeFixture(t *testing.T) (*pgx.Conn, string, string, string) {
	t.Helper()
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("requires MANTIS_PILOT_PG_DSN pointing to disposable PostgreSQL")
	}
	operator, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	schema := "relationship_upgrade_" + hex.EncodeToString(nonce[:])
	qSchema := pgx.Identifier{schema}.Sanitize()
	qRole := pgx.Identifier{schema + "_writer"}.Sanitize()
	t.Cleanup(func() {
		ctx := context.Background()
		if _, err := operator.Exec(ctx, "DROP SCHEMA IF EXISTS "+qSchema+" CASCADE; DROP ROLE IF EXISTS "+qRole); err != nil {
			t.Error(err)
		}
		operator.Close(ctx)
	})
	relationshipTestExec(t, operator, "CREATE ROLE "+qRole+" NOLOGIN; CREATE SCHEMA "+qSchema+"; SET search_path TO "+qSchema)
	return operator, qSchema, qRole, dsn
}

func relationshipTestExec(t *testing.T, conn *pgx.Conn, statement string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func relationshipSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("expected PostgreSQL error %s, got %v", code, err)
	}
}

func relationshipIssueID(n int) string {
	return fmt.Sprintf("94400000-0000-4000-8000-%012d", n)
}

func TestIssueRelationshipMigrationMixedUpgradeAndRuntimeWrites(t *testing.T) {
	operator, schema, role, dsn := relationshipUpgradeFixture(t)
	packaged, err := migrations.Load()
	if err != nil {
		t.Fatal(err)
	}
	var upgrade string
	for _, step := range packaged.Steps {
		if step.Version == 30 {
			upgrade = step.SQL
		}
		if step.Version < 30 {
			relationshipTestExec(t, operator, step.SQL)
		}
	}
	owner := relationshipIssueID(99)
	for n := 1; n <= 8; n++ {
		relationshipTestExec(t, operator, `INSERT INTO issues(id,project_id,category_id,reporter_id,summary,description,steps,additional_information,status,resolution,visibility)
			VALUES ($1,$2,$2,'actor','Relationship upgrade fixture','','','','new','open','public')`, relationshipIssueID(n), owner)
	}
	a, b, c, d := relationshipIssueID(1), relationshipIssueID(2), relationshipIssueID(3), relationshipIssueID(4)
	e, f, g, h := relationshipIssueID(5), relationshipIssueID(6), relationshipIssueID(7), relationshipIssueID(8)
	relationshipTestExec(t, operator, `INSERT INTO issue_relationships VALUES
		($1,$2,2),($2,$1,3),($3,$4,1),($4,$3,1),($4,$3,3),($5,$6,99),($7,$8,4)`, a, b, c, d, e, f, g, h)
	if upgrade != "" {
		relationshipTestExec(t, operator, upgrade)
	}

	// Epic 944 L3 checks a mixed populated upgrade alongside authorized read and lifecycle tests.
	var active, archived, held int
	if err := operator.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM issue_relationships),
		(SELECT count(*) FROM issue_relationship_import_rows),
		(SELECT count(*) FROM issue_relationship_quarantine)`).Scan(&active, &archived, &held); err != nil {
		t.Fatalf("mixed relationship upgrade: %v", err)
	}
	if active != 2 || archived != 7 || held != 2 {
		t.Fatalf("expected active, imported, quarantined counts 2/7/2, got %d/%d/%d", active, archived, held)
	}
	var exactRaw int
	if err := operator.QueryRow(t.Context(), `SELECT count(*) FROM issue_relationship_import_rows
		WHERE (source_issue_id=$1 AND target_issue_id=$2 AND relationship_type=1)
		OR (source_issue_id=$2 AND target_issue_id=$1 AND relationship_type IN (1,3))`, c, d).Scan(&exactRaw); err != nil || exactRaw != 3 {
		t.Fatalf("conflicting raw rows changed: %d, %v", exactRaw, err)
	}
	var kinds []int
	if err := operator.QueryRow(t.Context(), `SELECT array_agg(relationship_type ORDER BY relationship_type)
		FROM issue_relationship_projection WHERE source_issue_id=$1 AND target_issue_id=$2 AND id IS NULL AND version IS NULL`, c, d).Scan(&kinds); err != nil {
		t.Fatal(err)
	}
	if len(kinds) != 2 || kinds[0] != 1 || kinds[1] != 2 {
		t.Fatalf("expected distinct quarantined Related and Parent meanings, got %v", kinds)
	}
	var projectedUnsupported bool
	if err := operator.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM issue_relationship_projection WHERE source_issue_id=$1 AND target_issue_id=$2)`, e, f).Scan(&projectedUnsupported); err != nil || projectedUnsupported {
		t.Fatalf("unsupported raw row entered the workspace projection: %t, %v", projectedUnsupported, err)
	}
	var edgeID string
	var revision int64
	if err := operator.QueryRow(t.Context(), `SELECT id::text,version FROM issue_relationships WHERE source_issue_id=$1 AND target_issue_id=$2 AND relationship_type=2`, a, b).Scan(&edgeID, &revision); err != nil || revision != 1 {
		t.Fatalf("equivalent dependency did not converge to one active edge: revision %d, %v", revision, err)
	}

	relationshipTestExec(t, operator, "GRANT USAGE ON SCHEMA "+schema+" TO "+role)
	relationshipTestExec(t, operator, "GRANT SELECT ON issue_relationships, issue_relationship_projection TO "+role)
	relationshipTestExec(t, operator, "GRANT INSERT (source_issue_id,target_issue_id,relationship_type), UPDATE (relationship_type,version), DELETE ON issue_relationships TO "+role)
	relationshipTestExec(t, operator, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+role)
	runtime, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { runtime.Close(context.Background()) })
	relationshipTestExec(t, runtime, "SET ROLE "+role+"; SET search_path TO "+schema)
	var sameGuard, separateGuard bool
	if err := runtime.QueryRow(t.Context(), `SELECT issue_relationship_pair_lock_key($1,$2)=issue_relationship_pair_lock_key($2,$1),
		issue_relationship_pair_lock_key($1,$2)<>issue_relationship_pair_lock_key($1,$3)`, c, d, b).Scan(&sameGuard, &separateGuard); err != nil || !sameGuard || !separateGuard {
		t.Fatalf("relationship guards canonicalize only the requested pair: %t/%t, %v", sameGuard, separateGuard, err)
	}
	var visibleHeld int
	if err := runtime.QueryRow(t.Context(), `SELECT count(*) FROM issue_relationship_projection
		WHERE source_issue_id=$1 AND target_issue_id=$2 AND id IS NULL AND version IS NULL`, c, d).Scan(&visibleHeld); err != nil || visibleHeld != 2 {
		t.Fatalf("runtime compatibility relation omitted held exact meanings: %d, %v", visibleHeld, err)
	}
	var quarantined bool
	if err := runtime.QueryRow(t.Context(), `SELECT issue_relationship_pair_quarantined($1,$2)`, d, c).Scan(&quarantined); err != nil || !quarantined {
		t.Fatalf("reverse-order quarantine check = %t, %v", quarantined, err)
	}
	_, err = runtime.Exec(t.Context(), `SELECT source_issue_id FROM issue_relationship_import_rows`)
	relationshipSQLState(t, err, "42501")
	_, err = runtime.Exec(t.Context(), `SELECT source_issue_id FROM issue_relationship_quarantine`)
	relationshipSQLState(t, err, "42501")
	_, err = runtime.Exec(t.Context(), `INSERT INTO issue_relationships VALUES ($1,$2,1)`, d, c)
	relationshipSQLState(t, err, "23514")
	_, err = runtime.Exec(t.Context(), `INSERT INTO issue_relationship_projection (source_issue_id,target_issue_id,relationship_type) VALUES ($1,$2,1)`, b, c)
	relationshipSQLState(t, err, "55000")
	relationshipTestExec(t, runtime, `INSERT INTO issue_relationships VALUES ($1,$2,2)`, c, b)
	var relatedType int
	if err := runtime.QueryRow(t.Context(), `SELECT relationship_type FROM issue_relationships WHERE source_issue_id=$1 AND target_issue_id=$2`, b, c).Scan(&relatedType); err != nil || relatedType != 3 {
		t.Fatalf("unrelated reversed dependency did not normalize: %d, %v", relatedType, err)
	}
	_, err = runtime.Exec(t.Context(), `INSERT INTO issue_relationships VALUES ($1,$2,1)`, b, c)
	relationshipSQLState(t, err, "23505")
	_, err = runtime.Exec(t.Context(), `UPDATE issue_relationships SET relationship_type=1 WHERE id=$1::uuid`, edgeID)
	relationshipSQLState(t, err, "23514")
	relationshipTestExec(t, runtime, `UPDATE issue_relationships SET relationship_type=1,version=version+1 WHERE id=$1::uuid`, edgeID)
	if err := runtime.QueryRow(t.Context(), `SELECT version FROM issue_relationships WHERE id=$1::uuid AND relationship_type=1`, edgeID).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("edge replacement did not retain ID and advance version: %d, %v", revision, err)
	}
	_, err = runtime.Exec(t.Context(), `DELETE FROM issue_relationships WHERE id=$1::uuid AND version=1`, edgeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.QueryRow(t.Context(), `SELECT version FROM issue_relationships WHERE id=$1::uuid`, edgeID).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("stale delete affected the replacement edge: %d, %v", revision, err)
	}
}
