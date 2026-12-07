package web

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
)

// The byte-for-byte reference is the paired SR-85-0 capture at the pinned legacy commit.
// Capture TestCase 9e828a6d-4c56-45ca-a717-5196ac9e361f, result 794702ff-bd55-4670-a180-cf091a64f25e.
const legacyLookupSHA = "098cefbcbbf5e74772cf631822622b73f3d0540a59060f9ac7663c80ece22eb2"

type legacyLookupReference struct {
	SelectedViewThreshold  bool                      `json:"view_configuration_resolved_before_override"`
	OwningProjectRole      bool                      `json:"owning_project_access_level_applied"`
	PrivateVisibilityCases bool                      `json:"private_reporter_and_threshold_rules_verified"`
	Limited                map[string]map[string]int `json:"limited_view"`
}

type lookupCase struct {
	name          string
	legacyStatus  int
	targetAllowed bool
}

func compareLookupCases(cases []lookupCase) error {
	for _, test := range cases {
		if test.legacyStatus != http.StatusOK && test.legacyStatus != http.StatusForbidden {
			return fmt.Errorf("%s has unexpected legacy outcome %d", test.name, test.legacyStatus)
		}
		if allowed := test.legacyStatus == http.StatusOK; allowed != test.targetAllowed {
			return fmt.Errorf("%s authorization: target allowed %t, reference allowed %t", test.name, test.targetAllowed, allowed)
		}
	}
	return nil
}

func legacyReadIssueID(number int) string {
	return fmt.Sprintf("50505050-5050-4050-8050-%012d", number)
}

type limitedIssue struct {
	label string
	id    int
}

var limitedReadIssues = []limitedIssue{{"own", 701}, {"assigned", 702}, {"monitored", 703}, {"unrelated", 707}}

func seedLimitedReadIssues(t *testing.T, db *reportingDB) {
	t.Helper()
	for _, issue := range limitedReadIssues {
		reporter, assignee := secondActor, ""
		switch issue.label {
		case "own":
			reporter = firstActor
		case "assigned":
			assignee = firstActor
		}
		seedReadIssue(t, db, legacyReadIssueID(issue.id), publicProject, foreignCategory,
			reporter, "public", assignee, "matrix "+issue.label)
	}
	db.exec(t, "INSERT INTO issue_monitors VALUES ($1,$2)", legacyReadIssueID(703), firstActor)
}

func verifyReadOutcome(t *testing.T, server *Server, issueID, token string, change func(*http.Request)) bool {
	t.Helper()
	path := issueDetailPath + issueID
	response := visit(server, http.MethodGet, path, "", token, func(request *http.Request) {
		request.RequestURI = path
		if change != nil {
			change(request)
		}
	})
	if response.Code == http.StatusOK {
		detail := decodeIssueResponse(t, response.Code, response.Header(), response.Body.String())
		canonicalID, _, _ := strings.Cut(issueID, "?")
		if detail.ID != canonicalID {
			t.Fatalf("read returned issue %s; want %s", detail.ID, canonicalID)
		}
		return true
	}
	expectIssueResponse(t, response.Code, response.Header(), response.Body.String(), http.StatusNotFound, `{"error":"issue_unavailable"}`+"\n")
	return false
}

func runLookupAuthorizationCases(t *testing.T) []lookupCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy_lookup_access.json")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != legacyLookupSHA {
		t.Fatal("lookup reference differs from reproduced legacy capture")
	}
	var reference legacyLookupReference
	if err := json.Unmarshal(raw, &reference); err != nil {
		t.Fatal(err)
	}
	if !reference.SelectedViewThreshold || !reference.OwningProjectRole || !reference.PrivateVisibilityCases {
		t.Fatal("reference lacks the captured owning-project and private authorization exercises")
	}

	db, policies := projectDB(t)
	seedLimitedReadIssues(t, db)
	otherProjectIssue := legacyReadIssueID(705)
	foreignPrivate, ownPrivate := legacyReadIssueID(704), legacyReadIssueID(706)
	seedReadIssue(t, db, otherProjectIssue, publicProject, foreignCategory, firstActor, "public", "", "cross-project")
	seedReadIssue(t, db, foreignPrivate, pilotProject, pilotCategory, secondActor, "private", firstActor, "private assigned")
	seedReadIssue(t, db, ownPrivate, pilotProject, pilotCategory, firstActor, "private", "", "own private")
	db.exec(t, `INSERT INTO project_actor_roles VALUES ($1,25),($2,55);
		UPDATE project_members SET role_level=55 WHERE project_id=$3 AND actor_id=$1;
		INSERT INTO project_members (project_id,actor_id,role_level) VALUES ($4,$1,25);
		INSERT INTO project_issue_read_policies VALUES ($4,55,55,0,'none')`, firstActor, secondActor, pilotProject, publicProject)
	server, token, _ := verifyProjectSessions(t)
	attachIssueDB(server, db, policies)
	var results []lookupCase
	add := func(label string, expected int, issue string) {
		t.Helper()
		results = append(results, lookupCase{label, expected, verifyReadOutcome(t, server, issue, token, nil)})
	}

	// The legacy capture checked 55 from the selected project. Since the direct target
	// endpoint has no selected-project authority, apply the equivalent threshold to the owner.
	add("owning-project/reporting-role", 403, otherProjectIssue)
	results = append(results, lookupCase{"owning-project/client-role-ignored", 403, verifyReadOutcome(t, server,
		otherProjectIssue+"?project="+pilotProject, token, func(request *http.Request) {
			request.Header.Set("X-Project-Role", "55")
		})})
	db.exec(t, "UPDATE project_members SET role_level=55 WHERE project_id=$1 AND actor_id=$2", publicProject, firstActor)
	add("owning-project/developer-role", 200, otherProjectIssue)
	results = append(results, lookupCase{"owning-project/developer-with-client-selection", 200, verifyReadOutcome(t, server,
		otherProjectIssue+"?project="+pilotProject, token, func(request *http.Request) {
			request.Header.Set("X-Project-Role", "55")
		})})

	db.exec(t, `UPDATE project_members SET role_level=25 WHERE actor_id=$1;
		INSERT INTO project_issue_read_policies VALUES ($2,10,55,0,'none')`, firstActor, pilotProject)
	add("private/foreign-reporter-below-threshold", 403, foreignPrivate)
	add("private/own-reporter", 200, ownPrivate)
	db.exec(t, "UPDATE project_issue_read_policies SET private_threshold=10 WHERE project_id=$1", pilotProject)
	add("private/foreign-reporter-meets-threshold", 200, foreignPrivate)
	db.exec(t, "DELETE FROM project_members WHERE project_id=$1 AND actor_id=$2", pilotProject, firstActor)
	// Sequential revocation is a separate target control, not a byte from the capture.
	expectIssueAccess(t, server, token, ownPrivate, false)

	for _, mode := range []struct {
		legacy string
		target string
		level  int
	}{
		{"project_threshold", "project", 55},
		{"legacy_reporter_limit", "legacy_reporter", 26},
	} {
		db.exec(t, `UPDATE project_issue_read_policies SET read_threshold=10, limited_mode=$1,
			limited_threshold=$2 WHERE project_id=$3`, mode.target, mode.level, publicProject)
		for _, issue := range limitedReadIssues {
			add(mode.legacy+"/"+issue.label, reference.Limited[mode.legacy][issue.label], legacyReadIssueID(issue.id))
		}
	}
	return results
}

// SR-327-0 visibility/refusal. TestCase eb63fed8-025e-4cd5-bf6d-b2fdbb7511ec.
func TestIssueLookupAuthorizationReplay(t *testing.T) {
	if err := compareLookupCases(runLookupAuthorizationCases(t)); err != nil {
		t.Fatal(err)
	}
}

// SR-327-0 visibility/refusal. TestCase b98b1164-15f3-4666-b437-6017310dfbd0.
func TestIssueLookupAuthorizationBreak(t *testing.T) {
	cases := runLookupAuthorizationCases(t)
	if err := compareLookupCases(cases); err != nil {
		t.Fatalf("untampered comparator failed: %v", err)
	}
	const mutated = "legacy_reporter_limit/unrelated"
	for i := range cases {
		if cases[i].name == mutated {
			cases[i].legacyStatus = http.StatusOK
		}
	}
	if err := compareLookupCases(cases); err == nil || !strings.HasPrefix(err.Error(), mutated+" authorization:") {
		t.Fatalf("changed expected outcome should fail on %s, got %v", mutated, err)
	}
}
