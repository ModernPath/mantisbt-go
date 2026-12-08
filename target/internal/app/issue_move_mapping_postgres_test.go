package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"mantisbtmodern.local/pilot/internal/issues"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/migrations"
)

func TestIssueMoveMappingPostgres(t *testing.T) {
	dsn := os.Getenv("MANTIS_PILOT_PG_DSN")
	if dsn == "" {
		t.Skip("MANTIS_PILOT_PG_DSN unset")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool: %v", err)
	}
	defer pool.Close()

	pkg, err := migrations.Load()
	if err != nil {
		t.Fatalf("migrations.Load: %v", err)
	}
	for _, step := range pkg.Steps {
		if _, err := pool.Exec(ctx, step.SQL); err != nil {
			t.Fatalf("apply %s: %v", step.Name, err)
		}
	}

	const (
		srcProjID  = "10040000-0000-4000-8000-000000000001"
		dstProjID  = "10040000-0000-4000-8000-000000000002"
		srcCatID   = "10040000-0000-4000-8000-000000000003"
		dstCatID   = "10040000-0000-4000-8000-000000000004"
		issID      = "10040000-0000-4000-8000-000000000005"
		srcCarryID = "10040000-0000-4000-8000-000000000011"
		srcDropID  = "10040000-0000-4000-8000-000000000012"
		srcOnlyID  = "10040000-0000-4000-8000-000000000013"
		dstCarryID = "10040000-0000-4000-8000-000000000021"
		dstIncmpID = "10040000-0000-4000-8000-000000000022"
		dstReqID   = "10040000-0000-4000-8000-000000000023"
	)

	for _, stmt := range []string{
		`DELETE FROM issue_history WHERE issue_id = '` + issID + `'`,
		`DELETE FROM issue_lifecycle_field_values WHERE issue_id = '` + issID + `'`,
		`DELETE FROM project_lifecycle_field_definitions WHERE project_id IN ('` + srcProjID + `', '` + dstProjID + `')`,
		`DELETE FROM project_lifecycle_field_policies WHERE project_id IN ('` + srcProjID + `', '` + dstProjID + `')`,
		`DELETE FROM issues WHERE id = '` + issID + `'`,
		`DELETE FROM project_members WHERE project_id IN ('` + srcProjID + `', '` + dstProjID + `')`,
		`DELETE FROM project_categories WHERE id IN ('` + srcCatID + `', '` + dstCatID + `')`,
		`DELETE FROM projects WHERE id IN ('` + srcProjID + `', '` + dstProjID + `')`,
		`INSERT INTO projects (id, name, enabled, is_public) VALUES
			('` + srcProjID + `', 'Src1004', true, true),
			('` + dstProjID + `', 'Dst1004', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES
			('` + srcCatID + `', '` + srcProjID + `', 'General', true),
			('` + dstCatID + `', '` + dstProjID + `', 'General', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES
			('` + srcProjID + `', 'bob', 55),
			('` + dstProjID + `', 'bob', 55)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + srcProjID + `', '` + srcCatID + `', 'bob', 'Iss1004', 'd', '', '', 'new', 'open', 'public')`,
		// Source definitions: carry_key (string), incompat_key (string), src_only_key (string)
		`INSERT INTO project_lifecycle_field_definitions (id, project_id, field_key, label, field_type) VALUES
			('` + srcCarryID + `', '` + srcProjID + `', 'carry_key', 'Carry Key', 'string'),
			('` + srcDropID + `', '` + srcProjID + `', 'incompat_key', 'Incompat Key', 'string'),
			('` + srcOnlyID + `', '` + srcProjID + `', 'src_only_key', 'Source Only', 'string')`,
		// Destination definitions: carry_key (string), incompat_key (integer, incompatible), req_key (enum, required_on_resolve)
		`INSERT INTO project_lifecycle_field_definitions (id, project_id, field_key, label, field_type, required_on_resolve, enum_options) VALUES
			('` + dstCarryID + `', '` + dstProjID + `', 'carry_key', 'Carry Key', 'string', false, '[]'),
			('` + dstIncmpID + `', '` + dstProjID + `', 'incompat_key', 'Incompat Key', 'integer', false, '[]'),
			('` + dstReqID + `', '` + dstProjID + `', 'req_key', 'Required Key', 'enum', true, '["low","high"]')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed 1004: %v", err)
		}
	}

	policies := IssueMovePolicies{Reader: projectstore.New(pool)}

	// Seed source issue field values.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin seed values: %v", err)
	}
	if err := policies.SaveIssueLifecycleFieldValues(ctx, tx, "bob", srcProjID, issID, map[string]string{
		"carry_key":    "hello-world",
		"incompat_key": "not-an-int",
		"src_only_key": "drop-me",
	}); err != nil {
		t.Fatalf("SaveIssueLifecycleFieldValues: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit seed values: %v", err)
	}

	// 1. PlanIssueMoveMapping: verify carry, incompatible-type drop, missing-in-dest drop, and requires_input.
	plan, err := policies.PlanIssueMoveMapping(ctx, pool, "bob", issID, dstProjID)
	if err != nil {
		t.Fatalf("PlanIssueMoveMapping: %v", err)
	}
	if plan.CanApply {
		t.Fatalf("expected CanApply=false when required destination field is unfulfilled")
	}
	byKey := make(map[string]MoveFieldMappingEntry, len(plan.Entries))
	for _, e := range plan.Entries {
		byKey[e.FieldKey] = e
	}
	if got := byKey["carry_key"]; got.Disposition != MoveFieldCarry || got.DestFieldID != dstCarryID || got.Value != "hello-world" {
		t.Fatalf("carry_key entry = %+v", got)
	}
	if got := byKey["incompat_key"]; got.Disposition != MoveFieldDrop || got.Reason != "incompatible_type" {
		t.Fatalf("incompat_key entry = %+v", got)
	}
	if got := byKey["src_only_key"]; got.Disposition != MoveFieldDrop || got.Reason != "missing_in_destination" {
		t.Fatalf("src_only_key entry = %+v", got)
	}
	if got := byKey["req_key"]; got.Disposition != MoveFieldRequiresInput || got.DestFieldID != dstReqID || !got.Required {
		t.Fatalf("req_key entry = %+v", got)
	}

	// 2. ApplyIssueMoveMapping without required override must refuse.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin refuse tx: %v", err)
	}
	if err := policies.ApplyIssueMoveMapping(ctx, tx, "bob", issID, srcProjID, dstProjID, nil); !errors.Is(err, issues.ErrLifecycleFields) {
		t.Fatalf("expected ErrLifecycleFields when required field unfulfilled, got %v", err)
	}
	_ = tx.Rollback(ctx)

	// Verify project_id remained unchanged after refusal.
	var currentProj string
	if err := pool.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id = $1::uuid`, issID).Scan(&currentProj); err != nil {
		t.Fatalf("query project_id: %v", err)
	}
	if currentProj != srcProjID {
		t.Fatalf("expected project_id=%s after refusal, got %s", srcProjID, currentProj)
	}

	// 3. ApplyIssueMoveMapping with overrides succeeds atomically.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin apply tx: %v", err)
	}
	if err := policies.ApplyIssueMoveMapping(ctx, tx, "bob", issID, srcProjID, dstProjID, map[string]string{
		"req_key": "high",
	}); err != nil {
		t.Fatalf("ApplyIssueMoveMapping: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit apply tx: %v", err)
	}

	// Verify issue moved to dstProjID.
	if err := pool.QueryRow(ctx, `SELECT project_id::text FROM issues WHERE id = $1::uuid`, issID).Scan(&currentProj); err != nil {
		t.Fatalf("query moved project_id: %v", err)
	}
	if currentProj != dstProjID {
		t.Fatalf("expected project_id=%s after move, got %s", dstProjID, currentProj)
	}

	// Verify only destination field values exist (carry_key carried to dstCarryID, req_key saved to dstReqID, old source values deleted).
	rows, err := pool.Query(ctx, `SELECT field_id::text, value_text FROM issue_lifecycle_field_values WHERE issue_id = $1::uuid ORDER BY field_id`, issID)
	if err != nil {
		t.Fatalf("query field values: %v", err)
	}
	defer rows.Close()
	gotVals := make(map[string]string)
	for rows.Next() {
		var fid, val string
		if err := rows.Scan(&fid, &val); err != nil {
			t.Fatalf("scan field value: %v", err)
		}
		gotVals[fid] = val
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	if len(gotVals) != 2 || gotVals[dstCarryID] != "hello-world" || gotVals[dstReqID] != "high" {
		t.Fatalf("unexpected field values after move: %+v", gotVals)
	}

	// Verify issue_history ('issue_moved') was recorded.
	var histCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM issue_history WHERE issue_id = $1::uuid AND actor_id = 'bob' AND event_type = 'issue_moved'`, issID).Scan(&histCount); err != nil {
		t.Fatalf("query issue_history: %v", err)
	}
	if histCount != 1 {
		t.Fatalf("expected 1 issue_moved history row, got %d", histCount)
	}
}
