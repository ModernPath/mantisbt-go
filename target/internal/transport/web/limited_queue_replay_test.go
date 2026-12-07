package web

import (
	"encoding/json"
	"fmt"
	"mantisbtmodern.local/pilot/internal/app"
	projectpostgres "mantisbtmodern.local/pilot/internal/projects/postgres"
	reportingpostgres "mantisbtmodern.local/pilot/internal/reporting/postgres"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"testing"
)

type limitedQueuePage struct {
	IDs   []int  `json:"issue_ids"`
	Range [2]int `json:"range"`
	Total int    `json:"total"`
}

type limitedQueueMode struct {
	Queue    limitedQueuePage            `json:"queue"`
	Searches map[string]limitedQueuePage `json:"searches"`
	Direct   map[string]struct {
		Status int `json:"status"`
	} `json:"direct"`
}

var limitedRange = regexp.MustCompile(`id="queue-range">([0-9]+)–([0-9]+) of ([0-9]+)<`)

func compareLimitedQueue(t *testing.T, body string, want limitedQueuePage) bool {
	t.Helper()
	match := limitedRange.FindStringSubmatch(body)
	if len(match) != 4 {
		t.Fatal("queue range is absent")
	}
	var actual [3]int
	for i, value := range match[1:] {
		number, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		actual[i] = number
	}
	ids := make([]string, len(want.IDs))
	for i, id := range want.IDs {
		ids[i] = legacyReadIssueID(id)
	}
	return slices.Equal(queueRowIDs(body), ids) && actual == [3]int{want.Range[0], want.Range[1], want.Total}
}

func readLimitedQueueReference(t *testing.T) map[string]limitedQueueMode {
	t.Helper()
	raw, err := os.ReadFile("testdata/legacy_limited_queue.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Reference string                      `json:"legacy_reference"`
		Modes     map[string]limitedQueueMode `json:"visibility_modes"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Reference != "3c2f93d64fee9783154415b1aee99f733818601e" || len(fixture.Modes) != 3 {
		t.Fatal("unexpected legacy queue fixture")
	}
	return fixture.Modes
}

func attachLimitedQueueSearch(t *testing.T, db queueDB) {
	t.Helper()
	ddl, err := os.ReadFile("../../../migrations/0006_filter_compatibility.sql")
	if err != nil {
		t.Fatal(err)
	}
	db.exec(t, string(ddl))
	db.exec(t, "GRANT SELECT ON ALL TABLES IN SCHEMA "+db.schema+" TO "+db.role)
	projects := projectpostgres.New(db.pool)
	attachIssueDB(db.server, db.reportingDB, projects)
	config, provider := app.PilotCompatibility(20, false)
	queue := reportingpostgres.NewQueue(db.pool, db.access, provider)
	db.server.AttachQueue(queue)
	if err := db.server.AttachCompatibilityFilters(config, reportingpostgres.FilterStore{Pool: db.pool}, queue); err != nil {
		t.Fatal(err)
	}
}

func limitedQueueMismatches(t *testing.T, expected map[string]limitedQueueMode) []string {
	t.Helper()
	db := openWorkspaceQueueDB(t)
	seedLimitedReadIssues(t, db.reportingDB)
	db.exec(t, `INSERT INTO project_actor_roles VALUES ($1,25),($2,55);
		UPDATE issues SET summary='matrix reported' WHERE id=$3`, firstActor, secondActor, legacyReadIssueID(701))
	for i, id := range []int{701, 702, 703, 707} {
		db.exec(t, `UPDATE issues SET created_at='2024-01-10'::timestamptz-$1::int*interval '1 day',
			updated_at='2024-01-10'::timestamptz-$1::int*interval '1 day' WHERE id=$2`, i, legacyReadIssueID(id))
	}
	attachLimitedQueueSearch(t, db)

	scope := workspacePath + "?project=" + publicProject
	var differences []string
	for _, mode := range []struct {
		legacy, target string
		level          int
	}{
		{"unrestricted_control", "none", 0},
		{"project_threshold", "project", 55},
		{"legacy_reporter_limit", "legacy_reporter", 26},
	} {
		legacy, ok := expected[mode.legacy]
		if !ok {
			t.Fatalf("missing legacy mode %s", mode.legacy)
		}
		db.exec(t, `INSERT INTO project_issue_read_policies VALUES ($1,10,55,$2,$3)
			ON CONFLICT (project_id) DO UPDATE SET limited_threshold=$2, limited_mode=$3`,
			publicProject, mode.level, mode.target)
		ordinary := visit(db.server, http.MethodGet, scope, "", db.session, nil)
		expectResponse(t, ordinary, http.StatusOK, "")
		if !compareLimitedQueue(t, ordinary.Body.String(), legacy.Queue) {
			differences = append(differences, mode.legacy+"/queue")
		}
		expectWorkspaceText(t, ordinary.Body.String(), fmt.Sprintf(`id="count-new">%d<`, legacy.Queue.Total))
		expectWorkspaceText(t, ordinary.Body.String(), `id="count-in-progress">0<`)
		expectWorkspaceText(t, ordinary.Body.String(), `id="count-resolved">0<`)

		for _, term := range []string{"matrix", "reported", "assigned", "monitored", "unrelated"} {
			search := visit(db.server, http.MethodGet,
				"/workspace/search?project="+publicProject+"&search="+url.QueryEscape(term), "", db.session,
				func(req *http.Request) {
					req.Header.Set("Sec-Fetch-Site", "same-origin")
					req.Header.Set("Sec-Fetch-Mode", "navigate")
					req.Header.Set("Sec-Fetch-Dest", "document")
				})
			if search.Code != http.StatusSeeOther {
				t.Fatalf("%s/search/%s: temporary search returned %d, want 303", mode.legacy, term, search.Code)
			}
			location, err := url.Parse(search.Header().Get("Location"))
			if err != nil || location.IsAbs() || location.Path != workspacePath ||
				location.Query().Get("view") != "temporary" || location.Query().Get("project") != publicProject ||
				location.Query().Get("filter") == "" {
				t.Fatalf("%s/search/%s: invalid temporary destination %v", mode.legacy, term, location)
			}
			page := visit(db.server, http.MethodGet, location.RequestURI(), "", db.session, nil)
			expectResponse(t, page, http.StatusOK, "")
			if !compareLimitedQueue(t, page.Body.String(), legacy.Searches[term]) {
				differences = append(differences, mode.legacy+"/search/"+term)
			}
			expectWorkspaceText(t, page.Body.String(), fmt.Sprintf(`id="count-new">%d<`, legacy.Queue.Total))
		}
		for relationship, id := range map[string]int{"reported": 701, "assigned": 702, "monitored": 703, "unrelated": 707} {
			allowed := verifyReadOutcome(t, db.server, legacyReadIssueID(id), db.session, nil)
			if allowed != (legacy.Direct[relationship].Status == http.StatusOK) {
				differences = append(differences, mode.legacy+"/detail/"+relationship)
			}
		}
	}
	return differences
}

// SR-327-0: queue/search replay TestCase a6faca3c-0731-4d01-950d-db2754051e76.
func TestLimitedQueueLegacyReplay(t *testing.T) {
	if diff := limitedQueueMismatches(t, readLimitedQueueReference(t)); len(diff) != 0 {
		t.Fatalf("unexpected legacy comparison differences: %v", diff)
	}
}

// SR-327-0: monitored-search break TestCase 502f320c-5576-445f-8e73-cc1349761123.
func TestLimitedQueueLegacyBreak(t *testing.T) {
	expect := readLimitedQueueReference(t)
	expect["legacy_reporter_limit"].Searches["monitored"] = limitedQueuePage{
		IDs: []int{703}, Range: [2]int{1, 1}, Total: 1,
	}
	if got := limitedQueueMismatches(t, expect); !slices.Equal(got, []string{"legacy_reporter_limit/search/monitored"}) {
		t.Fatalf("break must reject only the modified monitored expectation, got %v", got)
	}
}
