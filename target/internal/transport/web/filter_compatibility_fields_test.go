package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/reporting"
)

func seedRetainedFieldIssues(t *testing.T, db filterDB, finalID int) {
	t.Helper()
	supplementalScopeIDs(t, db)
	for id := 701; id <= finalID; id++ {
		actor, visibility := firstActor, "public"
		if id == 703 {
			visibility = "private"
		}
		if id == 704 {
			actor, visibility = secondActor, "private"
		}
		db.issue(t, id, actor, fmt.Sprintf("Selector case %d", id), "", "", "", "new", visibility)
	}
	db.exec(t, `UPDATE issues SET project_id=$1,category_id=$2 WHERE id=$3;
		UPDATE issues SET project_id=$4 WHERE id=$5`,
		publicProject, foreignCategory, workspaceFixtureID(705), otherPrivate, workspaceFixtureID(706))
}

func assertRetainedFieldRows(t *testing.T, db filterDB, location string, want ...int) {
	t.Helper()
	if got := supplementalRows(t, db, location); !slices.Equal(got, want) {
		t.Fatalf("visible issue IDs = %v; want %v", got, want)
	}
}

func retainedFieldWorking(t *testing.T, db filterDB, scope string) reporting.CompatibilityFilter {
	t.Helper()
	filter, err := db.store.Working(context.Background(), firstActor, scope, db.config.Defaults(false))
	if err != nil {
		t.Fatal(err)
	}
	return filter
}

func assertTemporaryFieldRefusal(t *testing.T, db filterDB, rawQuery string) {
	t.Helper()
	before := supplementalWorkingBytes(t, db, pilotProject)
	response := visit(db.server, http.MethodGet, searchFilterPath+"?"+db.scope+"&"+rawQuery,
		"", db.session, filterNavigation)
	if response.Code != 400 || response.Body.String() != "Invalid issue filter.\n" ||
		response.Header().Get("Location") != "" || supplementalWorkingBytes(t, db, pilotProject) != before {
		t.Fatalf("invalid temporary input got status %d, Location %q, body %q, or changed working state",
			response.Code, response.Header().Get("Location"), response.Body.String())
	}
}

// SR-128-0 / SR-129-0 direct controls from the pinned enums-run-a legacy observation.
func TestCompatibilityRetainedEnumsAndHideStatus(t *testing.T) {
	db := openFilterDB(t)
	seedRetainedFieldIssues(t, db, 706)
	db.exec(t, `UPDATE issues i SET severity=f.severity, projection=f.projection, priority=f.priority,
		reproducibility=f.reproducibility,status=f.status,resolution=f.resolution
		FROM (VALUES
			(701,70,10,30,50,'new','open'), (702,50,70,30,10,'in-progress','fixed'),
			(703,70,10,50,10,'closed','fixed'), (704,70,70,50,50,'new','fixed'),
			(705,70,70,50,50,'new','fixed'), (706,70,70,50,50,'new','fixed')
		) f(id,severity,projection,priority,reproducibility,status,resolution)
		WHERE i.legacy_issue_id=f.id`)
	for _, test := range []struct {
		name, field, value string
		want               []int
	}{
		{"severity", "severity", "70", []int{701, 703}},
		{"projection", "projection", "70", []int{702}},
		{"priority", "priority", "50", []int{703}},
		{"resolution", "resolution", "20", []int{702, 703}},
		{"status", "status", "90", []int{703}},
		{"unknown_enum", "severity", "777", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := url.Values{test.field: {test.value}, "hide_status": {"-2"}, "project_id": {"1"}}
			before := supplementalWorkingBytes(t, db, pilotProject)
			assertRetainedFieldRows(t, db, supplementalSearch(t, db, db.scope, values), test.want...)
			if got := supplementalWorkingBytes(t, db, pilotProject); got != before {
				t.Fatal("temporary enum selection changed working state")
			}
			assertRetainedFieldRows(t, db, supplementalWorkingChoice(t, db, db.scope, values), test.want...)
			number, err := strconv.ParseInt(test.value, 10, 64)
			if err != nil || !slices.Equal(db.working(t).Numbers[test.field], []int64{number}) {
				t.Fatalf("persisted %s did not retain %s", test.field, test.value)
			}
		})
	}

	t.Run("all_authorized_projects", func(t *testing.T) {
		assertRetainedFieldRows(t, db, supplementalSearch(t, db, "", url.Values{
			"project_id": {"0"}, "severity": {"70"}, "hide_status": {"-2"},
		}), 701, 703, 705)
	})
	t.Run("working_only_reproducibility", func(t *testing.T) {
		values := url.Values{"project_id": {"1"}, "reproducibility": {"50"}, "hide_status": {"-2"}}
		assertRetainedFieldRows(t, db, supplementalWorkingChoice(t, db, db.scope, values), 701)
		// The pinned temporary route silently ignored reproducibility. The target refuses unsupported fields.
		assertTemporaryFieldRefusal(t, db, "reproducibility=50")
	})

	for _, test := range []struct {
		name, mode, status string
		want               []int
		storedStatus       []int64
		storedHide         int64
	}{
		{"advanced_hide", "advanced", "", []int{701, 702}, []int64{10, 20, 30, 40, 50}, -2},
		{"advanced_contradiction", "advanced", "90", []int{701, 702, 703}, []int64{0}, -2},
		{"simple_hide", "simple", "", []int{701, 702}, []int64{0}, 80},
		{"simple_contradiction", "simple", "90", []int{703}, []int64{90}, -2},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := url.Values{"project_id": {"1"}, "hide_status": {"80"}}
			if test.status != "" {
				values.Set("status", test.status)
			}
			if test.mode == "advanced" {
				assertRetainedFieldRows(t, db, supplementalSearch(t, db, db.scope, values), test.want...)
			}
			values.Set("view_type", test.mode)
			assertRetainedFieldRows(t, db, supplementalWorkingChoice(t, db, db.scope, values), test.want...)
			stored := db.working(t)
			if string(stored.View) != test.mode || !slices.Equal(stored.Numbers["status"], test.storedStatus) ||
				!slices.Equal(stored.Numbers["hide_status"], []int64{test.storedHide}) {
				t.Fatalf("stored enum view = %s; status = %v; hide = %v", stored.View, stored.Numbers["status"], stored.Numbers["hide_status"])
			}
		})
	}
	t.Run("malformed_integer", func(t *testing.T) {
		assertTemporaryFieldRefusal(t, db, "severity=invalid")
		working := supplementalWorkingURL(db.scope)
		before := supplementalWorkingBytes(t, db, pilotProject)
		form := db.action(t, working, db.session, "fresh", url.Values{"severity": {"invalid"}})
		response := visit(db.server, http.MethodPost, filterActionsPath, form, db.session, nil)
		if response.Code != 400 || response.Body.String() != "Invalid issue filter.\n" ||
			response.Header().Get("Location") != "" || supplementalWorkingBytes(t, db, pilotProject) != before {
			t.Fatalf("invalid working input got %d %q or changed persistent state", response.Code, response.Body.String())
		}
	})
}

// SR-128-0 / SR-129-0 direct controls from the pinned versions-run-a legacy observation.
func TestCompatibilityRetainedVersionAndBuildSelectors(t *testing.T) {
	db := openFilterDB(t)
	seedRetainedFieldIssues(t, db, 706)
	const shared = "Shared fixture value"
	db.exec(t, `UPDATE issues i SET build=f.build, version=f.reported, fixed_in_version=f.fixed, target_version=f.target
		FROM (VALUES
			(701,$1,'Reported alpha','Fixed alpha','Target alpha'),
			(702,'Build bravo',$1,'Fixed bravo',$1), (703,'','','',''),
			(704,$1,$1,$1,$1), (705,$1,$1,$1,'Target outside'), (706,$1,$1,$1,$1)
		) f(id,build,reported,fixed,target) WHERE i.legacy_issue_id=f.id`, shared)
	assertSelection := func(t *testing.T, scope, legacyScope, field string, selectors []string, want ...int) {
		t.Helper()
		params := url.Values{"project_id": {legacyScope}}
		if len(selectors) != 0 {
			params[field+"[]"] = selectors
		}
		project := strings.TrimPrefix(scope, "project=")
		before := supplementalWorkingBytes(t, db, project)
		assertRetainedFieldRows(t, db, supplementalSearch(t, db, scope, params), want...)
		if supplementalWorkingBytes(t, db, project) != before {
			t.Fatal("temporary version/build selection changed working state")
		}
		assertRetainedFieldRows(t, db, supplementalWorkingChoice(t, db, scope, params), want...)
		if len(selectors) == 0 {
			selectors = []string{"0"}
		}
		if got := retainedFieldWorking(t, db, project).Strings[field]; !slices.Equal(got, selectors) {
			t.Fatalf("working %s = %v; want %v", field, got, selectors)
		}
	}
	for _, test := range []struct {
		field string
		want  []int
	}{
		{"build", []int{701, 705}}, {"version", []int{702, 705}},
		{"fixed_in_version", []int{705}}, {"target_version", []int{702}},
	} {
		t.Run(test.field, func(t *testing.T) {
			assertSelection(t, "", "0", test.field, []string{shared}, test.want...)
			assertSelection(t, "", "0", test.field, []string{"-2"}, 703)
			assertSelection(t, "", "0", test.field, []string{""}, 703)
		})
	}
	t.Run("reported_version_special_cases", func(t *testing.T) {
		assertSelection(t, "", "0", "version", nil, 701, 702, 703, 705)
		assertSelection(t, db.scope, "1", "version", []string{shared}, 702)
		assertSelection(t, "", "0", "version", []string{shared, "-2"}, 702, 703, 705)
	})
	t.Run("malformed_version_encoding", func(t *testing.T) {
		assertTemporaryFieldRefusal(t, db, "version=%ZZ")
	})
}

// SR-128-0 / SR-129-0 direct controls from the pinned profiles-run-a legacy observation.
func TestCompatibilityRetainedProfileAndEnvironmentSelectors(t *testing.T) {
	db := openFilterDB(t)
	seedRetainedFieldIssues(t, db, 709)
	db.exec(t, `UPDATE issues i SET profile_id=f.profile_id,platform=f.platform,os=f.os,os_build=f.os_build
		FROM (VALUES
			(701,94191,'Hardware Alpha','System Iris','Build Red'),
			(702,94191,'Hardware Beta','System Quartz','Build Blue'),
			(703,94192,'Hardware Alpha','System Quartz','Build Blue'),
			(704,94191,'Hardware Alpha','System Iris','Build Red'),
			(705,94192,'Hardware Beta','System Iris','Build Blue'),
			(706,94191,'Hardware Alpha','System Iris','Build Red'),
			(707,NULL,'','System Sand','Build Green'),
			(708,94191,'Hardware Gamma','','Build Green'),
			(709,94192,'Hardware Gamma','System Sand','')
		) f(id,profile_id,platform,os,os_build) WHERE i.legacy_issue_id=f.id`)
	for _, test := range []struct {
		name        string
		scope       string
		legacyScope string
		values      url.Values
		want        []int
	}{
		{"unset_request", "", "0", url.Values{}, []int{701, 702, 703, 705, 707, 708, 709}},
		{"profile", "", "0", url.Values{"profile_id[]": {"94191"}}, []int{701, 702, 708}},
		{"platform", "", "0", url.Values{"platform[]": {"Hardware Alpha"}}, []int{701, 703}},
		{"os", "", "0", url.Values{"os[]": {"System Iris"}}, []int{701, 705}},
		{"os_build", "", "0", url.Values{"os_build[]": {"Build Red"}}, []int{701}},
		{"platform_none", "", "0", url.Values{"platform[]": {"-2"}}, []int{707}},
		{"os_none", "", "0", url.Values{"os[]": {"-2"}}, []int{708}},
		{"os_build_none", "", "0", url.Values{"os_build[]": {"-2"}}, []int{709}},
		{"scope_first_project", db.scope, "1", url.Values{"profile_id[]": {"94192"}}, []int{703, 709}},
		{"scope_other_project", "project=" + publicProject, "702", url.Values{"profile_id[]": {"94192"}}, []int{705}},
		{"combined", "", "0", url.Values{"profile_id[]": {"94191"}, "platform[]": {"Hardware Alpha"},
			"os[]": {"System Iris"}, "os_build[]": {"Build Red"}}, []int{701}},
		// These safe typed target outcomes differ from the legacy queue's 404 for each selection.
		{"profile_none", "", "0", url.Values{"profile_id[]": {"-2"}}, []int{707}},
		{"profile_or_none", "", "0", url.Values{"profile_id[]": {"94192", "-2"}}, []int{703, 705, 707, 709}},
		{"unknown_profile", "", "0", url.Values{"profile_id[]": {"94200"}}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.values.Set("project_id", test.legacyScope)
			project := strings.TrimPrefix(test.scope, "project=")
			before := supplementalWorkingBytes(t, db, project)
			assertRetainedFieldRows(t, db, supplementalSearch(t, db, test.scope, test.values), test.want...)
			if supplementalWorkingBytes(t, db, project) != before {
				t.Fatal("temporary profile/environment selection changed working state")
			}
			assertRetainedFieldRows(t, db, supplementalWorkingChoice(t, db, test.scope, test.values), test.want...)
			stored := retainedFieldWorking(t, db, project)
			for _, name := range []string{"platform", "os", "os_build"} {
				want := test.values[name+"[]"]
				if len(want) == 0 {
					want = []string{"0"}
				}
				if got := stored.Strings[name]; !slices.Equal(got, want) {
					t.Fatalf("working %s = %v; want %v", name, got, want)
				}
			}
			want := []int64{0}
			if values := test.values["profile_id[]"]; len(values) != 0 {
				want = make([]int64, len(values))
				for i, value := range values {
					parsed, err := strconv.ParseInt(value, 10, 64)
					if err != nil {
						t.Fatal(err)
					}
					want[i] = parsed
				}
			}
			if got := stored.Numbers["profile_id"]; !slices.Equal(got, want) {
				t.Fatalf("working profile_id = %v; want %v", got, want)
			}
		})
	}
	t.Run("malformed_profile", func(t *testing.T) {
		assertTemporaryFieldRefusal(t, db, "profile_id=invalid")
	})
}
