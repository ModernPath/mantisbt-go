package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"mantisbtmodern.local/pilot/internal/issues"
	projectstore "mantisbtmodern.local/pilot/internal/projects/postgres"
)

func TestIssueRevisionsAndFormattingPostgres(t *testing.T) {
	pool := dependencyTestPool(t)
	ctx := context.Background()

	const (
		projID  = "94700000-0000-4000-8000-000000000001"
		catID   = "94700000-0000-4000-8000-000000000002"
		issID   = "94700000-0000-4000-8000-000000000003"
		notePub     = "94700000-0000-4000-8000-000000000004"
		notePrv     = "94700000-0000-4000-8000-000000000005"
		noteByBob   = "94700000-0000-4000-8000-000000000006"
		noteRetired = "94700000-0000-4000-8000-000000000007"
	)

	for _, stmt := range []string{
		`INSERT INTO projects (id, name, enabled, is_public) VALUES ('` + projID + `', 'Proj947', true, true)`,
		`INSERT INTO project_categories (id, project_id, name, enabled) VALUES ('` + catID + `', '` + projID + `', 'C1', true)`,
		`INSERT INTO project_members (project_id, actor_id, role_level) VALUES ('` + projID + `', 'alice', 25), ('` + projID + `', 'bob', 55), ('` + projID + `', 'carol', 25)`,
		`INSERT INTO project_formatting_policies (project_id, format_profile, markdown_enabled, autolink_urls, autolink_issues, revision_view_threshold) VALUES ('` + projID + `', 'markdown', true, true, true, 55)`,
		`INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility) VALUES
			('` + issID + `', '` + projID + `', '` + catID + `', 'alice', 'Iss947', 'desc-54', '', '', 'new', 'open', 'public')`,
		`INSERT INTO issue_notes (id, issue_id, author_id, note, visibility, retired_at) VALUES
			('` + notePub + `', '` + issID + `', 'alice', 'note-54', 'public', NULL),
			('` + notePrv + `', '` + issID + `', 'bob', 'priv-note', 'private', NULL),
			('` + noteByBob + `', '` + issID + `', 'bob', 'bob-note', 'public', NULL),
			('` + noteRetired + `', '` + issID + `', 'bob', '', 'public', current_timestamp)`,
		`INSERT INTO issue_note_revisions (issue_id, note_id, version, actor_id, previous_body, body, created_at) VALUES
			('` + issID + `', '` + noteByBob + `', 2, 'bob', 'bob-1', 'bob-note', current_timestamp),
			('` + issID + `', '` + noteRetired + `', 2, 'bob', 'ret-1', 'retired-note', current_timestamp)`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed 947: %v", err)
		}
	}

	// Seed 54 versions for description (v1 original by alice, v2..v54 edits by bob).
	var changeID string
	if err := pool.QueryRow(ctx, `INSERT INTO issue_changes (issue_id, revision, actor_id, occurred_at) VALUES ($1::uuid, 2, 'bob', current_timestamp) RETURNING id::text`, issID).Scan(&changeID); err != nil {
		t.Fatalf("seed change: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO issue_field_revisions (issue_id, field_key, version, change_id, body, actor_id, occurred_at, provenance) VALUES ($1::uuid, 'description', 1, $2::uuid, 'desc-1', 'alice', current_timestamp, 'original')`, issID, changeID); err != nil {
		t.Fatalf("seed v1: %v", err)
	}
	for v := 2; v <= 54; v++ {
		if _, err := pool.Exec(ctx, `INSERT INTO issue_field_revisions (issue_id, field_key, version, change_id, body, actor_id, occurred_at, provenance) VALUES ($1::uuid, 'description', $2, $3::uuid, $4, 'bob', current_timestamp, 'edit')`,
			issID, v, changeID, fmt.Sprintf("desc-%d", v)); err != nil {
			t.Fatalf("seed v%d: %v", v, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO issue_note_revisions (issue_id, note_id, version, actor_id, previous_body, body, created_at) VALUES ($1::uuid, $2::uuid, $3, 'bob', $4, $5, current_timestamp)`,
			issID, notePub, v, fmt.Sprintf("note-%d", v-1), fmt.Sprintf("note-%d", v)); err != nil {
			t.Fatalf("seed note v%d: %v", v, err)
		}
	}

	reader := NewIssueReader(pool, projectstore.New(pool), tagTestProfiles{"alice": "alice", "bob": "bob", "carol": "carol"})

	// 1. Authorization: carol (reporter, non-author) is blocked by revision_view_threshold=55.
	if _, err := reader.ListIssueFieldRevisions(ctx, "carol", issID, "description", 0, 25); !errors.Is(err, issues.ErrRevisionForbidden) {
		t.Fatalf("expected ErrRevisionForbidden for carol, got %v", err)
	}
	// Reporter alice can still view revisions of her own issue.
	p1, err := reader.ListIssueFieldRevisions(ctx, "alice", issID, "description", 0, 50) // clamped to 25
	if err != nil || len(p1) != 25 || p1[0].Version != 54 || p1[24].Version != 30 {
		t.Fatalf("page1 field revisions len=%d err=%v", len(p1), err)
	}
	p2, err := reader.ListIssueFieldRevisions(ctx, "bob", issID, "description", p1[len(p1)-1].Version, 25)
	if err != nil || len(p2) != 25 || p2[0].Version != 29 || p2[24].Version != 5 {
		t.Fatalf("page2 field revisions len=%d err=%v", len(p2), err)
	}
	p3, err := reader.ListIssueFieldRevisions(ctx, "bob", issID, "description", p2[len(p2)-1].Version, 25)
	if err != nil || len(p3) != 4 || p3[3].Version != 1 || *p3[3].ActorID != "alice" || p3[3].Provenance != "original" {
		t.Fatalf("page3 field revisions = %+v, err=%v", p3, err)
	}

	// 2. Note revisions keyset pagination & private note visibility.
	np1, err := reader.ListNoteRevisions(ctx, "bob", issID, notePub, 0, 25)
	if err != nil || len(np1) != 25 || np1[0].Version != 54 {
		t.Fatalf("note page1 len=%d err=%v", len(np1), err)
	}
	np2, err := reader.ListNoteRevisions(ctx, "bob", issID, notePub, np1[len(np1)-1].Version, 25)
	if err != nil || len(np2) != 25 || np2[0].Version != 29 {
		t.Fatalf("note page2 len=%d err=%v", len(np2), err)
	}
	np3, err := reader.ListNoteRevisions(ctx, "bob", issID, notePub, np2[len(np2)-1].Version, 25)
	if err != nil || len(np3) != 4 || np3[2].Version != 2 || np3[2].PreviousBody != "note-1" || np3[3].Version != 1 || np3[3].ActorID == nil || *np3[3].ActorID != "alice" || np3[3].CreatedAt == nil || np3[3].Body != "note-1" {
		t.Fatalf("note page3 = %+v, err=%v", np3, err)
	}
	if _, err := reader.ListNoteRevisions(ctx, "alice", issID, notePrv, 0, 25); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("expected ErrIssueUnavailable for private note, got %v", err)
	}
	// Note author vs issue reporter threshold: alice is issue reporter (role 25 < 55) so she can read her own notePub,
	// but is forbidden from reading bob's noteByBob.
	if _, err := reader.ListNoteRevisions(ctx, "alice", issID, notePub, 0, 25); err != nil {
		t.Fatalf("expected note author alice to read notePub, got %v", err)
	}
	if _, err := reader.ListNoteRevisions(ctx, "alice", issID, noteByBob, 0, 25); !errors.Is(err, issues.ErrRevisionForbidden) {
		t.Fatalf("expected ErrRevisionForbidden for issue reporter alice on bob's note, got %v", err)
	}
	// Retired note exclusion: both Go reader and SQL read_note_revisions exclude retired notes.
	if _, err := reader.ListNoteRevisions(ctx, "bob", issID, noteRetired, 0, 25); !errors.Is(err, issues.ErrIssueUnavailable) {
		t.Fatalf("expected ErrIssueUnavailable for retired note, got %v", err)
	}
	var retiredSQLCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM read_note_revisions($1::uuid, $2::uuid, 0, 25)`, issID, noteRetired).Scan(&retiredSQLCount); err != nil || retiredSQLCount != 0 {
		t.Fatalf("expected 0 SQL rows for retired note, got %d (err=%v)", retiredSQLCount, err)
	}

	// 3. Formatting: 8 combinations + XSS & hidden issue safety.
	canRead := func(id int) bool { return id == 42 }
	sample := "# Title\n<script>alert(1)</script> [bad](javascript:alert(1)) https://example.com user@example.com #42 #99\n`https://code.example #42 user@code.example`\n\n| Col A | Col B |\n| --- | --- |\n| val 1 | val 2 |"
	for _, md := range []bool{false, true} {
		for _, urls := range []bool{false, true} {
			for _, iss := range []bool{false, true} {
				prof := issues.FormattingProfile{MarkdownEnabled: md, AutolinkURLs: urls, AutolinkIssues: iss}
				out := issues.RenderIssueText(sample, prof, canRead)
				if strings.Contains(out, "<script>") || strings.Contains(out, `href="javascript:`) {
					t.Fatalf("unsafe HTML leaked for (%v,%v,%v): %s", md, urls, iss, out)
				}
				if strings.Contains(out, `<a href="/workspace/issues/99">`) {
					t.Fatalf("unauthorized #99 linked: %s", out)
				}
				if iss && !strings.Contains(out, `<a href="/workspace/issues/42">#42</a>`) {
					t.Fatalf("authorized #42 not linked: %s", out)
				}
				if urls && !strings.Contains(out, `<a href="mailto:user@example.com">user@example.com</a>`) {
					t.Fatalf("email autolink missing for (%v,%v,%v): %s", md, urls, iss, out)
				}
				if strings.Contains(out, "code.example</a>") || strings.Contains(out, `href="/workspace/issues/42">#42</a></code>`) {
					t.Fatalf("code span was not protected for (%v,%v,%v): %s", md, urls, iss, out)
				}
				if md {
					if !strings.Contains(out, "<h1>Title</h1>") {
						t.Fatalf("markdown heading missing: %s", out)
					}
					if !strings.Contains(out, "<code>https://code.example #42 user@code.example</code>") {
						t.Fatalf("markdown code span missing: %s", out)
					}
					if !strings.Contains(out, `<table class="table table-nonfluid"><thead><tr><th>Col A</th><th>Col B</th></tr></thead><tbody><tr><td>val 1</td><td>val 2</td></tr></tbody></table>`) {
						t.Fatalf("markdown table missing: %s", out)
					}
				}
			}
		}
	}

	// 4. Two-connection REPEATABLE READ snapshot coherence.
	conn1, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire conn1: %v", err)
	}
	defer conn1.Release()
	conn2, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire conn2: %v", err)
	}
	defer conn2.Release()

	tx1, err := conn1.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin repeatable read tx1: %v", err)
	}
	defer tx1.Rollback(ctx)
	profBefore, err := reader.readFormattingPolicyTx(ctx, tx1, projID)
	if err != nil || profBefore.RevisionViewThreshold != 55 {
		t.Fatalf("tx1 initial policy = %+v, err=%v", profBefore, err)
	}

	// Concurrent commit on conn2 adds v55 field/note revisions and raises threshold to 70.
	if _, err := conn2.Exec(ctx, `UPDATE project_formatting_policies SET revision_view_threshold=70 WHERE project_id=$1::uuid`, projID); err != nil {
		t.Fatalf("conn2 update policy: %v", err)
	}
	if _, err := conn2.Exec(ctx, `INSERT INTO issue_field_revisions (issue_id, field_key, version, change_id, body, actor_id, occurred_at, provenance) VALUES ($1::uuid, 'description', 55, $2::uuid, 'desc-55', 'bob', current_timestamp, 'edit')`, issID, changeID); err != nil {
		t.Fatalf("conn2 insert field v55: %v", err)
	}
	if _, err := conn2.Exec(ctx, `INSERT INTO issue_note_revisions (issue_id, note_id, version, actor_id, previous_body, body, created_at) VALUES ($1::uuid, $2::uuid, 55, 'bob', 'note-54', 'note-55', current_timestamp)`, issID, notePub); err != nil {
		t.Fatalf("conn2 insert note v55: %v", err)
	}

	// tx1 must still observe the snapshot from before conn2 committed.
	profSnap, err := reader.readFormattingPolicyTx(ctx, tx1, projID)
	if err != nil || profSnap.RevisionViewThreshold != 55 {
		t.Fatalf("tx1 snapshot policy = %+v, err=%v", profSnap, err)
	}
	var snapFieldTop, snapNoteTop int64
	if err := tx1.QueryRow(ctx, `SELECT version FROM read_issue_field_revisions($1::uuid, 'description', 0, 1)`, issID).Scan(&snapFieldTop); err != nil || snapFieldTop != 54 {
		t.Fatalf("tx1 snapshot field top = %d, err=%v", snapFieldTop, err)
	}
	if err := tx1.QueryRow(ctx, `SELECT version FROM read_note_revisions($1::uuid, $2::uuid, 0, 1)`, issID, notePub).Scan(&snapNoteTop); err != nil || snapNoteTop != 54 {
		t.Fatalf("tx1 snapshot note top = %d, err=%v", snapNoteTop, err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("commit tx1: %v", err)
	}

	// New transactions after conn2 commit see threshold=70 (blocking bob=55) and v55 for reporter/author alice.
	if _, err := reader.ListIssueFieldRevisions(ctx, "bob", issID, "description", 0, 1); !errors.Is(err, issues.ErrRevisionForbidden) {
		t.Fatalf("expected ErrRevisionForbidden for bob after threshold=70, got %v", err)
	}
	afterField, err := reader.ListIssueFieldRevisions(ctx, "alice", issID, "description", 0, 1)
	if err != nil || len(afterField) != 1 || afterField[0].Version != 55 {
		t.Fatalf("after conn2 field top = %+v, err=%v", afterField, err)
	}
	afterNote, err := reader.ListNoteRevisions(ctx, "alice", issID, notePub, 0, 1)
	if err != nil || len(afterNote) != 1 || afterNote[0].Version != 55 {
		t.Fatalf("after conn2 note top = %+v, err=%v", afterNote, err)
	}
}
