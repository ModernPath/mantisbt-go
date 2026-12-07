package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/issues"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
)

// Epic 944 R1: issue and edge admission are tested through the real HTTPS route
// with the PostgreSQL writer and independent state readback.
func TestIssueRelationshipPostgresRemovalConfirmationRefusals(t *testing.T) {
	db, from := noteFixture(t)
	to, unrelated := workspaceFixtureID(802), workspaceFixtureID(803)
	ctx := context.Background()
	db.insert(t, 803, pilotProject, pilotCategory, firstActor, "new", "public", "2025-01-15", "2025-01-15", false)
	db.exec(t, `UPDATE project_members SET role_level=70 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, "GRANT INSERT, UPDATE, DELETE ON issue_relationships TO "+db.role)
	db.exec(t, "GRANT UPDATE (updated_at) ON issues TO "+db.role)
	db.exec(t, "GRANT INSERT ON issue_relationship_activity TO "+db.role)
	db.exec(t, "GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO "+db.role)
	reader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	if err := db.server.AttachIssueRelationships(reader); err != nil {
		t.Fatal(err)
	}
	if err := reader.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipParentOf); err != nil {
		t.Fatal(err)
	}
	var edgeID string
	if err := db.admin.QueryRow(ctx, `SELECT id::text FROM issue_relationships WHERE source_issue_id=$1 AND target_issue_id=$2`, from, to).Scan(&edgeID); err != nil {
		t.Fatal(err)
	}
	send := issueLifecycleHTTPS(t, db.server)
	path := issueRelationshipPath(from) + "/" + edgeID
	getProof := func() string {
		t.Helper()
		status, _, body := send(http.MethodGet, path+"/confirmation", db.session, "", http.Header{})
		var envelope struct{ Proof string }
		if status != http.StatusOK || json.Unmarshal([]byte(body), &envelope) != nil || envelope.Proof == "" {
			t.Fatalf("relationship confirmation = %d %q", status, body)
		}
		return envelope.Proof
	}
	deleteRequest := func(target, origin, proof string, want int) string {
		t.Helper()
		status, _, body := send(http.MethodDelete, target, db.session, "", http.Header{
			"Origin": {origin}, relationshipProofHeader: {proof},
		})
		if status != want || strings.Contains(body, "Queue issue 802") {
			t.Fatalf("DELETE %s returned %d %q, want %d without sibling metadata", target, status, body, want)
		}
		return body
	}
	proof := getProof()
	deleteRequest(path, "https://different-origin.invalid", proof, http.StatusForbidden)
	deleteRequest(path, testOrigin, "bad-proof", http.StatusForbidden)
	wrongParent := issueRelationshipPath(unrelated) + "/" + edgeID
	deleteRequest(wrongParent, testOrigin, proof, http.StatusForbidden)
	status, _, missing := send(http.MethodGet, wrongParent+"/confirmation", db.session, "", http.Header{})
	if status != http.StatusNotFound || strings.Contains(missing, "Queue issue 802") {
		t.Fatalf("wrong-parent confirmation = %d %s", status, missing)
	}
	if err := reader.PutIssueRelationship(ctx, firstActor, from, to, issues.RelationshipRelated); err != nil {
		t.Fatal(err)
	}
	deleteRequest(path, testOrigin, proof, http.StatusConflict)
	proof = getProof()
	db.exec(t, `UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2`, pilotProject, firstActor)
	db.exec(t, `UPDATE issues SET status='resolved',legacy_status=80 WHERE id=$1`, from)
	deleteRequest(path, testOrigin, proof, http.StatusForbidden)
	db.exec(t, `UPDATE issues SET status='new',legacy_status=10 WHERE id=$1`, from)
	db.exec(t, `UPDATE issues SET visibility='private',reporter_id=$2 WHERE id=$1`, to, secondActor)
	if hidden := deleteRequest(path, testOrigin, proof, http.StatusNotFound); hidden != missing {
		t.Fatalf("hidden sibling differed from a missing relation: %q and %q", hidden, missing)
	}
	db.exec(t, `UPDATE issues SET visibility='public' WHERE id=$1`, to)
	// The operator can hold an existing pair before reconciliation. Neither a
	// fresh confirmation nor a previously minted proof should remain usable.
	db.exec(t, `INSERT INTO issue_relationship_quarantine (source_issue_id,target_issue_id) VALUES ($1,$2)`, from, to)
	status, _, quarantined := send(http.MethodGet, path+"/confirmation", db.session, "", http.Header{})
	if status != http.StatusNotFound || quarantined != missing {
		t.Fatalf("quarantined confirmation = %d, want uniform unavailable", status)
	}
	deleteRequest(path, testOrigin, proof, http.StatusForbidden)
	detail, err := reader.ReadIssue(ctx, firstActor, from)
	if err != nil || len(detail.Relationships) != 1 || !detail.Relationships[0].ReadOnly ||
		detail.Relationships[0].ID != "" || detail.Relationships[0].Version != 0 {
		t.Fatalf("held pair Inspector projection = %+v, err=%v", detail.Relationships, err)
	}
	var version int64
	var events int
	if err := db.admin.QueryRow(ctx, `SELECT version, (SELECT count(*) FROM issue_relationship_activity)
		FROM issue_relationships WHERE id=$1::uuid`, edgeID).Scan(&version, &events); err != nil || version != 2 || events != 4 {
		t.Fatalf("refusal changed the edge or attribution: version=%d events=%d err=%v", version, events, err)
	}
}
