package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/app"
	issuepostgres "mantisbtmodern.local/pilot/internal/issues/postgres"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	"mantisbtmodern.local/pilot/internal/triage"
	triagepostgres "mantisbtmodern.local/pilot/internal/triage/postgres"
)

type recordingTriageProvider struct {
	requests []triage.ProviderRequest
	onReview func()
}

func (provider *recordingTriageProvider) Review(ctx context.Context, request triage.ProviderRequest) ([]byte, error) {
	provider.requests = append(provider.requests, request)
	if provider.onReview != nil {
		provider.onReview()
	}
	return (triage.DeterministicProvider{}).Review(ctx, request)
}

func TestTriageRehearsalPostgresProviderReceivesAuthorizedAllowlist(t *testing.T) {
	db := openFilterDB(t)
	db.exec(t, `UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$1;
		UPDATE project_members SET role_level=55 WHERE project_id=$2 AND actor_id=$1;
		INSERT INTO project_issue_read_policies (project_id,read_threshold,private_threshold,limited_threshold,limited_mode)
		VALUES ($2,10,70,0,'none') ON CONFLICT (project_id) DO UPDATE SET read_threshold=10,
		private_threshold=70,limited_threshold=0,limited_mode='none'`, firstActor, pilotProject)
	sourceID, originalID := workspaceFixtureID(801), workspaceFixtureID(802)
	db.issue(t, 801, firstActor, "Search queue reload shows a duplicate row",
		"Duplicate queue row after nightly reload. See https://example.test/PRIVATE-URL and anonymous@example.test. "+
			strings.Repeat("w", 872)+" `CUTOFF-CODE-MARKER "+strings.Repeat("x", 140)+"`",
		"STEPS-EXCLUDED-MARKER", "EXTRA-EXCLUDED-MARKER", "new", "public")
	db.issue(t, 802, secondActor, "Duplicate row on nightly search queue reload",
		"The nightly search queue reload shows a duplicate row", "", "", "resolved", "public")
	db.issue(t, 803, secondActor, "Duplicate row on nightly search queue reload PRIVATE-ISSUE-MARKER",
		"The nightly search queue reload shows a duplicate row", "", "", "new", "private")
	db.issue(t, 804, secondActor, "Duplicate row on nightly search queue reload OTHER-PROJECT-MARKER",
		"The nightly search queue reload shows a duplicate row", "", "", "new", "public")
	db.exec(t, `UPDATE issues SET project_id=$1,category_id=$2 WHERE id=$3;
		INSERT INTO issue_notes (issue_id,author_id,note,visibility) VALUES
		($4,$5,'PRIVATE-NOTE-MARKER','private'),($4,$6,'AUTHOR-OWNED-NOTE-MARKER','public')`,
		publicProject, foreignCategory, workspaceFixtureID(804), sourceID, secondActor, firstActor)
	db.issue(t, 805, secondActor, "Search notification badge color",
		"LONG-FIELD-MARKER "+strings.Repeat("q", 32768), "", "", "new", "public")
	for ordinal := 806; ordinal < 812; ordinal++ {
		db.issue(t, ordinal, secondActor, "Search notification badge color", "Badge contrast remains low", "", "", "new", "public")
	}

	issueReader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	catalogue := triagepostgres.NewCatalogue(db.pool, issueReader)
	provider := &recordingTriageProvider{}
	reviewer := triage.NewReviewer(catalogue, provider)
	ctx := context.Background()
	outcome, err := reviewer.Review(ctx, firstActor, sourceID)
	if err != nil || outcome.Source.ID != sourceID || outcome.Original == nil || outcome.Original.ID != originalID {
		t.Fatalf("expected the authorized resolved original, review = %+v, %v", outcome, err)
	}
	if len(provider.requests) != 1 || len(provider.requests[0].Candidates) != triage.MaxCandidates {
		t.Fatalf("unexpected number of provider calls or candidates: %+v", provider.requests)
	}
	payload, err := json.Marshal(provider.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{
		"PRIVATE-ISSUE-MARKER", "OTHER-PROJECT-MARKER", "PRIVATE-NOTE-MARKER", "AUTHOR-OWNED-NOTE-MARKER",
		"STEPS-EXCLUDED-MARKER", "EXTRA-EXCLUDED-MARKER", "CUTOFF-CODE-MARKER", "LONG-FIELD-MARKER", "example.test", sourceID, originalID, firstActor, secondActor,
		outcome.Source.Revision, outcome.Original.Revision, pilotProject,
	} {
		if strings.Contains(string(payload), forbidden) {
			t.Fatalf("provider payload includes %q: %s", forbidden, payload)
		}
	}
	if err := reviewer.CheckOutcome(ctx, firstActor, outcome); err != nil {
		t.Fatalf("authorized result is no longer visible: %v", err)
	}

	provider.onReview = func() { db.exec(t, `UPDATE issues SET visibility='private' WHERE id=$1`, originalID) }
	if next, err := reviewer.Review(ctx, firstActor, sourceID); !errors.Is(err, triage.ErrStale) || next.Original != nil {
		t.Fatalf("provider in-flight scope withdrawal returned %+v, %v", next, err)
	}
	if err := reviewer.CheckOutcome(ctx, firstActor, outcome); !errors.Is(err, triage.ErrStale) {
		t.Fatalf("previous result survived withdrawal: %v", err)
	}
	calls := len(provider.requests)
	db.exec(t, `UPDATE project_actor_roles SET role_level=25 WHERE actor_id=$1;
		UPDATE project_members SET role_level=25 WHERE project_id=$2 AND actor_id=$1`, firstActor, pilotProject)
	if _, err := reviewer.Review(ctx, firstActor, sourceID); !errors.Is(err, triage.ErrUnavailable) || len(provider.requests) != calls {
		t.Fatalf("role withdrawal reached provider or returned wrong error: %v", err)
	}
	var edges, history int
	if err := db.admin.QueryRow(ctx, `SELECT (SELECT count(*) FROM issue_relationships), (SELECT count(*) FROM issue_history)`).Scan(&edges, &history); err != nil || edges != 0 || history != 0 {
		t.Fatalf("triage review altered issue data: edges=%d history=%d err=%v", edges, history, err)
	}
}

func TestTriageRehearsalPostgresCandidatePoolAndFullTextRevision(t *testing.T) {
	db := openFilterDB(t)
	db.exec(t, `UPDATE project_actor_roles SET role_level=55 WHERE actor_id=$1;
		UPDATE project_members SET role_level=55 WHERE project_id=$2 AND actor_id=$1`, firstActor, pilotProject)
	sourceID, originalID := workspaceFixtureID(820), workspaceFixtureID(821)
	db.issue(t, 820, firstActor, "Quartz ledger mismatch", "Quartz ledger mismatch", "", "", "new", "public")
	db.issue(t, 821, secondActor, "Quartz ledger mismatch", strings.Repeat("q", 1500)+" prior tail", "", "", "new", "public")
	db.exec(t, `INSERT INTO issues (id,project_id,category_id,reporter_id,summary,description,steps,additional_information,
		status,resolution,visibility,created_at,updated_at,legacy_issue_id)
		SELECT gen_random_uuid(),$1,$2,$3,'Unrelated notification','','','','new','open','public',
		'2025-02-01','2025-02-01',90000+n FROM generate_series(1,100) n`, pilotProject, pilotCategory, secondActor)
	issueReader := issuepostgres.NewIssueReader(db.pool, projectpostgres.New(db.pool), app.IssueProfiles{Identity: db.server.sessions})
	catalogue := triagepostgres.NewCatalogue(db.pool, issueReader)
	ctx := context.Background()
	withinCap, err := catalogue.Read(ctx, firstActor, sourceID)
	if err != nil || len(withinCap.Candidates) != 0 {
		t.Fatalf("candidate outside the 100 visible recent issues entered the pool: %+v, %v", withinCap, err)
	}
	db.exec(t, `DELETE FROM issues WHERE legacy_issue_id=90001`)
	withOriginal, err := catalogue.Read(ctx, firstActor, sourceID)
	if err != nil || len(withOriginal.Candidates) != 1 || withOriginal.Candidates[0].Ref.ID != originalID {
		t.Fatalf("relevant original at pool boundary was excluded: %+v, %v", withOriginal, err)
	}
	refs := []triage.IssueRef{withOriginal.Candidates[0].Ref}
	if current, err := catalogue.Current(ctx, firstActor, withOriginal.Source.Ref, refs); err != nil || !current {
		t.Fatalf("current evidence validation = %t, %v", current, err)
	}
	db.exec(t, `UPDATE issues SET description=left(description,1500)||' changed tail' WHERE id=$1`, originalID)
	if current, err := catalogue.Current(ctx, firstActor, withOriginal.Source.Ref, refs); err != nil || current {
		t.Fatalf("evidence accepted a content edit outside its excerpt with the same timestamp: %t, %v", current, err)
	}
}
