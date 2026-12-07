package main

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/migration"
	"mantisbtmodern.local/pilot/internal/migration/legacytest"
)

func (f importFixture) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var value *string
	if err := f.admin.QueryRow(t.Context(), strings.ReplaceAll(sql, "@.", f.schema+"."), args...).Scan(&value); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	if value == nil {
		return "<null>"
	}
	return *value
}

func legacyAttachment(id, issue, note, user int, content string) string {
	return "INSERT INTO mantis_bug_file_table (id, bug_id, bugnote_id, user_id, diskfile, folder, filename, filesize, file_type, content, date_added) VALUES (" +
		itoa(id) + ", " + itoa(issue) + ", " + itoa(note) + ", " + itoa(user) + ", 'disk-" + itoa(id) + "', '', 'file-" + itoa(id) + ".txt', " +
		itoa(len(content)) + ", 'text/plain', convert_to('" + content + "', 'UTF8'), 1735689800);\n"
}

func itoa(value int) string { return strconv.Itoa(value) }

func expectException(t *testing.T, f importFixture, group, key, reason string) {
	t.Helper()
	got, ok := f.exception(t, group, key)
	if !ok || got != reason {
		t.Fatalf("%s %s exception %q, want %q", group, key, got, reason)
	}
	if f.mapped(t, group, key) {
		t.Fatalf("%s %s is held but has a key-map entry", group, key)
	}
}

// TestCase cbebab74-d62e-493d-adf0-a51c6f43af7a
func TestLoadHoldsIssuesWithUnmappedActors(t *testing.T) {
	source := legacytest.New(t, `INSERT INTO mantis_category_table (id, project_id, user_id, name, status) VALUES
			(8001, 751, 7403, 'Handled by an inactive account', 1), (8002, 751, 7402, 'Handled by the manager', 1);
		`+legacyIssue(issueSeed{8101, 751, 7401, 7403, 753, 10, 10, 10})+
		legacyNote(8201, 8101, 7401, 10)+legacyHistory(8301, 8101, 7401, 1, "", "", "")+
		`INSERT INTO mantis_bug_monitor_table (bug_id, user_id) VALUES (8101, 7402), (7601, 7403);
		INSERT INTO mantis_bug_relationship_table (id, source_bug_id, destination_bug_id, relationship_type) VALUES (8401, 8101, 7601, 1);
		`+legacyAttachment(8501, 8101, 0, 7401, "abc")+
		legacyIssue(issueSeed{8102, 751, 7401, 0, 753, 10, 10, 10})+legacyNote(8202, 8102, 7403, 10)+
		legacyIssue(issueSeed{8103, 751, 7401, 0, 753, 10, 10, 10})+legacyAttachment(8502, 8103, 0, 7403, "def")+
		legacyIssue(issueSeed{8104, 751, 7401, 0, 753, 10, 10, 10})+legacyHistory(8302, 8104, 7499, 0, "status", "10", "50"))
	bundle := extractBundle(t, source)
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	actor := migration.ReasonUnmappedActor
	// SR-381 c:7842821f an issue with an unmapped reporter, handler, history actor, note author or uploader is held with its dependents.
	for _, held := range [][2]string{
		{"issues", "7602"}, {"issues", "8101"}, {"issues", "8102"}, {"issues", "8103"}, {"issues", "8104"},
		{"notes", "8201"}, {"history", "8301"}, {"monitors", "8101:7402"}, {"relationships", "8401"}, {"attachments", "8501"},
		{"notes", "8202"}, {"attachments", "8502"}, {"history", "8302"},
		{"history", "7822"}, {"history", "7823"}, {"history", "7824"}, {"notes", "7712"}, {"attachments", "7812"},
		// SR-381 c:7842821f a monitor or membership with an unmapped actor is held alone.
		{"monitors", "7601:7403"}, {"memberships", "751:7403"},
		// SR-381 c:7842821f a category whose default handler is unmapped is held.
		{"categories", "8001"},
	} {
		expectException(t, fixture, held[0], held[1], actor)
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.issues WHERE legacy_issue_id IN (7602, 8101, 8102, 8103, 8104)`); got != 0 {
		t.Fatalf("SR-381 c:7842821f %d held issues were written", got)
	}
	// SR-381 c:7842821f the other rows of the batch load.
	if got := fixture.count(t, `SELECT count(*) FROM @.issue_monitors m JOIN @.issues i ON i.id=m.issue_id WHERE i.legacy_issue_id=7601`); got != 1 {
		t.Fatalf("SR-381 c:7842821f issue 7601 has %d monitors, want the mapped one", got)
	}
	if got := fixture.text(t, `SELECT string_agg(actor_id, ',' ORDER BY actor_id) FROM @.project_members m JOIN @.projects p ON p.id=m.project_id WHERE p.legacy_project_id=751`); got != "actor-7401" {
		t.Fatalf("SR-381 c:7842821f project 751 members %s", got)
	}
	if got := fixture.text(t, `SELECT default_handler_id FROM @.project_categories WHERE name='Handled by the manager'`); got != "actor-7402" {
		t.Fatalf("SR-381 c:7842821f mapped default handler %s", got)
	}
	if fixture.count(t, `SELECT count(*) FROM @.project_categories WHERE name='Handled by an inactive account'`) != 0 {
		t.Fatal("SR-381 c:7842821f the held category was written")
	}
	assertCountsAddUp(t, fixture.report(t, bundle), bundle.Manifest)
}

// TestCase 48291d7e-2a12-4b76-8997-5cad34091ea9
func TestLoadHoldsRowsWithMissingReferences(t *testing.T) {
	source := legacytest.New(t, legacyProject(762, "Second parent", true, 10, false)+
		legacyProject(763, "Two parents", true, 10, false)+legacyProject(764, "Cycle A", true, 10, false)+
		legacyProject(765, "Cycle B", true, 10, false)+legacyProject(769, "Not selected", true, 10, false)+
		`INSERT INTO mantis_project_hierarchy_table (parent_id, child_id, inherit_parent) VALUES
			(751, 763, false), (762, 763, false), (764, 765, false), (765, 764, false);
		INSERT INTO mantis_category_table (id, project_id, user_id, name, status) VALUES
			(8090, 769, 0, 'Unselected category', 1), (8003, 751, 7403, 'Held category', 1);
		`+legacyIssue(issueSeed{8104, 751, 7401, 0, 754, 10, 10, 10})+
		legacyIssue(issueSeed{8105, 751, 7401, 0, 8003, 10, 10, 10})+
		legacyIssue(issueSeed{8999, 769, 7401, 0, 8090, 10, 10, 10})+
		`INSERT INTO mantis_bug_relationship_table (id, source_bug_id, destination_bug_id, relationship_type) VALUES (8402, 7601, 8999, 1);
		INSERT INTO mantis_bug_file_table (id, bug_id, bugnote_id, user_id, diskfile, folder, filename, filesize, file_type, content, date_added)
			VALUES (7814, 7601, 0, 7401, 'f3a1disk', '/srv/mantis/upload/', 'on-disk.log', 42, 'text/plain', ''::bytea, 1735689702);`)
	extracted := extractBundle(t, source, 751, 752, 763, 764, 765)
	// A note of an issue that is not in the bundle.
	bundle := rebundle(t, extracted, func(rows map[string][]migration.Row) {
		rows["notes"] = append(rows["notes"], migration.Row{"id": int64(8203), "bug_id": int64(8998), "reporter_id": int64(7401),
			"view_state": int64(10), "date_submitted": int64(1735689900), "last_modified": int64(1735689900),
			"bugnote_text_id": int64(8203), "note": "Orphan note"})
	})
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	missing := migration.ReasonMissingReference
	// SR-381 c:5011001a a row whose required reference is missing or held is held with its reason.
	expectException(t, fixture, "notes", "8203", missing)
	expectException(t, fixture, "issues", "8104", missing)
	expectException(t, fixture, "issues", "8105", missing)
	expectException(t, fixture, "relationships", "8402", missing)
	// SR-381 c:5011001a a second parent link and one that closes a cycle are held as hierarchy rows.
	expectException(t, fixture, "hierarchy", "762:763", "second parent")
	expectException(t, fixture, "hierarchy", "765:764", "parent cycle")
	parent := func(project int) string {
		return fixture.text(t, `SELECT parent.legacy_project_id::text FROM @.projects child LEFT JOIN @.projects parent ON parent.id=child.parent_project_id
			WHERE child.legacy_project_id=$1`, project)
	}
	if parent(763) != "751" || parent(765) != "764" || parent(764) != "<null>" || parent(762) != "<null>" {
		t.Fatalf("SR-381 c:5011001a kept parents 763=%s 765=%s 764=%s 762=%s", parent(763), parent(765), parent(764), parent(762))
	}
	// SR-381 c:5011001a an attachment stored outside the database counts as held.
	expectException(t, fixture, "attachments", "7814", migration.ReasonOutsideDatabase)
	report := fixture.report(t, bundle)
	assertCountsAddUp(t, report, bundle.Manifest)
	for _, group := range report.Groups {
		if group.Group == "attachments" && group.Held != 2 {
			t.Fatalf("SR-381 c:5011001a attachments held %d, want the private-issue file and the disk file", group.Held)
		}
	}
}

// TestCase f2423d00-2042-449e-9aa4-00378616e181
func TestLoadHoldsAttachmentWithMismatchedBytes(t *testing.T) {
	source := legacytest.New(t, legacyAttachment(7815, 7601, 0, 7401, "fifteen bytes!!")+
		legacyAttachment(7816, 7601, 7711, 7402, "sixteen bytes..."))
	bundle := extractBundle(t, source)
	same := []byte("Joined fixture public issue attachment\n")
	copy(same, "XXXXXX")
	if err := os.WriteFile(migration.AttachmentPath(bundle.Dir, "7811"), same, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(migration.AttachmentPath(bundle.Dir, "7815"), []byte("fifteen"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	// SR-381 c:a682d130 changed bytes of the same size, and a shorter file, are held without an attachment row.
	for _, key := range []string{"7811", "7815"} {
		expectException(t, fixture, "attachments", key, migration.ReasonContentMismatch)
		if got := fixture.count(t, `SELECT count(*) FROM @.issue_attachment_source_aliases WHERE source_file_id=$1`, key); got != 0 {
			t.Fatalf("SR-381 c:a682d130 attachment %s was written", key)
		}
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.issue_attachments a JOIN @.issue_attachment_source_aliases s ON s.attachment_id=a.id
		WHERE s.source_file_id='7816' AND a.bytes=convert_to('sixteen bytes...', 'UTF8') AND a.note_id IS NOT NULL`); got != 1 {
		t.Fatal("SR-381 c:a682d130 the matching attachment did not load with its note")
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.issue_attachments`); got != 1 {
		t.Fatalf("SR-381 c:a682d130 %d attachment rows, want only the matching one", got)
	}
}

// TestCase 5a724e31-49fa-45bf-b16f-7ef29c551418
func TestTransformVersionOneMapsIssueCodesAndTimes(t *testing.T) {
	seed := legacyProject(761, "Codes project", true, 10, true)
	type expected struct {
		seed                        issueSeed
		status, resolution, visible string
		assignee                    string
	}
	cases := []expected{
		{issueSeed{8601, 761, 7401, 0, 1, 10, 10, 10}, "new", "open", "public", "<null>"},
		{issueSeed{8602, 761, 7401, 7402, 1, 20, 20, 50}, "new", "fixed", "private", "actor-7402"},
		{issueSeed{8603, 761, 7401, 0, 1, 30, 30, 10}, "new", "reopened", "public", "<null>"},
		{issueSeed{8604, 761, 7401, 0, 1, 40, 40, 50}, "new", "unable-to-reproduce", "private", "<null>"},
		{issueSeed{8605, 761, 7401, 0, 1, 50, 50, 10}, "in-progress", "not-fixable", "public", "<null>"},
		{issueSeed{8606, 761, 7401, 0, 1, 80, 60, 10}, "resolved", "duplicate", "public", "<null>"},
		{issueSeed{8607, 761, 7401, 0, 1, 90, 70, 10}, "closed", "no-change-required", "public", "<null>"},
		{issueSeed{8608, 761, 7401, 0, 1, 10, 80, 10}, "new", "suspended", "public", "<null>"},
		{issueSeed{8609, 761, 7401, 0, 1, 10, 90, 10}, "new", "wont-fix", "public", "<null>"},
	}
	for _, c := range cases {
		seed += legacyIssue(c.seed)
	}
	seed += legacyIssue(issueSeed{8610, 761, 7401, 0, 1, 60, 10, 10}) + legacyNote(8710, 8610, 7401, 10) +
		legacyHistory(8810, 8610, 7401, 1, "", "", "") +
		legacyIssue(issueSeed{8611, 761, 7401, 0, 1, 10, 100, 10}) +
		legacyIssue(issueSeed{8612, 761, 7401, 0, 1, 10, 10, 30}) +
		`INSERT INTO mantis_bug_monitor_table (bug_id, user_id) VALUES (8610, 7402);
		INSERT INTO mantis_bug_relationship_table (id, source_bug_id, destination_bug_id, relationship_type) VALUES (8411, 8601, 8610, 1);`
	source := legacytest.New(t, seed)
	bundle := extractBundle(t, source, 761)
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	for _, c := range cases {
		id := c.seed.id
		// SR-379 c:9c887623 status, resolution, visibility, assignee, codes and UTC times.
		got := fixture.text(t, `SELECT concat_ws('|', status, legacy_status, resolution, legacy_resolution, visibility, COALESCE(assignee_id, '<null>'),
			severity, priority, reproducibility, projection, to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'),
			to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS'), summary, description, steps, additional_information,
			build, version, fixed_in_version, target_version, platform, os, os_build, sticky)
			FROM @.issues WHERE legacy_issue_id=$1`, id)
		created := fixture.text(t, `SELECT to_char(to_timestamp($1::bigint) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS')`, 1735700000+id)
		updated := fixture.text(t, `SELECT to_char(to_timestamp($1::bigint) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS')`, 1735703600+id)
		n := itoa(id)
		want := strings.Join([]string{c.status, itoa(c.seed.status), c.resolution, itoa(c.seed.resolution), c.visible, c.assignee,
			"70", "40", "30", "20", created, updated, "Issue " + n, "Body " + n, "Steps " + n, "Info " + n,
			"b" + n, "v" + n, "f" + n, "t" + n, "p" + n, "o" + n, "ob" + n, "true"}, "|")
		if got != want {
			t.Fatalf("SR-379 c:9c887623 issue %d\n got %s\nwant %s", id, got, want)
		}
		// SR-379 c:5774cc0e the issue loads with its own project's copy of the global category.
		if category := fixture.text(t, `SELECT c.name || '@' || p.legacy_project_id FROM @.issues i JOIN @.project_categories c ON c.id=i.category_id
			JOIN @.projects p ON p.id=c.project_id WHERE i.legacy_issue_id=$1`, id); category != "General@761" {
			t.Fatalf("SR-379 c:9c887623 issue %d category %s", id, category)
		}
	}
	// SR-379 c:9c887623 any other status, resolution or view state holds the issue with its dependents.
	enum := migration.ReasonUnmappedEnum
	for _, held := range [][2]string{{"issues", "8610"}, {"issues", "8611"}, {"issues", "8612"}, {"notes", "8710"},
		{"history", "8810"}, {"monitors", "8610:7402"}, {"relationships", "8411"}} {
		expectException(t, fixture, held[0], held[1], enum)
	}
	if got := fixture.count(t, `SELECT count(*) FROM @.issues WHERE legacy_issue_id IN (8610, 8611, 8612)`); got != 0 {
		t.Fatalf("SR-379 c:9c887623 %d unmapped issues were written", got)
	}
}

// TestCase f92f5c55-43bd-4de2-8c19-924d9b6b162e
func TestTransformVersionOneMapsProjectCategoryMemberNoteHistoryAndRelationshipCodes(t *testing.T) {
	seed := legacyActors(7404, 7405, 7406) +
		legacyProject(761, "Codes parent", true, 10, true) + legacyProject(762, "Codes child", true, 50, false) +
		legacyProject(766, "Codes disabled", false, 10, true) + legacyProject(767, "Codes unmapped", true, 30, false) +
		`INSERT INTO mantis_project_hierarchy_table (parent_id, child_id, inherit_parent) VALUES (761, 762, true), (761, 766, true);
		INSERT INTO mantis_category_table (id, project_id, user_id, name, status) VALUES
			(8011, 761, 0, 'Parent category', 1), (8012, 762, 0, 'Child disabled category', 0), (8013, 761, 0, 'Odd status', 5);
		INSERT INTO mantis_project_user_list_table (project_id, user_id, access_level) VALUES
			(761, 7401, 10), (761, 7402, 25), (761, 7404, 40), (761, 7405, 55), (761, 7406, 70), (762, 7401, 90), (762, 7402, 30);
		` +
		legacyIssue(issueSeed{8701, 761, 7401, 0, 1, 10, 10, 10}) + legacyIssue(issueSeed{8702, 762, 7401, 0, 8011, 10, 10, 10}) +
		legacyIssue(issueSeed{8703, 766, 7401, 0, 1, 10, 10, 10}) + legacyIssue(issueSeed{8704, 766, 7401, 0, 754, 10, 10, 10}) +
		legacyIssue(issueSeed{8705, 762, 7401, 0, 8012, 10, 10, 10}) + legacyIssue(issueSeed{8706, 761, 7401, 0, 8011, 10, 10, 10}) +
		legacyIssue(issueSeed{8707, 761, 7401, 0, 1, 10, 10, 10}) +
		legacyNote(8721, 8701, 7401, 10) + legacyNote(8722, 8701, 7402, 50) + legacyNote(8723, 8701, 7401, 30) +
		legacyHistory(8731, 8701, 7401, 1, "", "", "") + legacyHistory(8732, 8701, 7402, 0, "status", "10", "50") +
		legacyHistory(8733, 8701, 7401, 6, "", "", "") + legacyHistory(8734, 8701, 7401, 2, "", "8721", "") +
		legacyHistory(8735, 8701, 7402, 11, "", "10", "8722") + legacyHistory(8736, 8701, 7401, 9, "", "report.txt", "0") +
		legacyHistory(8737, 8701, 7402, 12, "", "", "") + legacyHistory(8738, 8701, 7402, 0, "handler_id", "0", "7402") +
		legacyHistory(8739, 8701, 7401, 100, "", "", "") + legacyHistory(8740, 8701, 7401, 2, "", "8799", "") +
		legacyHistory(8741, 8701, 7401, 10, "", "old.txt", "8721") + legacyHistory(8742, 8707, 7401, 22, "", "", "") +
		`INSERT INTO mantis_bug_relationship_table (id, source_bug_id, destination_bug_id, relationship_type) VALUES
			(8441, 8701, 8702, 0), (8442, 8702, 8701, 1), (8443, 8701, 8706, 2), (8444, 8706, 8701, 3), (8445, 8701, 8703, 4),
			(8446, 8701, 8702, 5), (8447, 8701, 8701, 1);`
	source := legacytest.New(t, seed)
	bundle := extractBundle(t, source, 761, 762, 766, 767)
	fixture := provisionImport(t)
	fixture.mustLoad(t, bundle, migration.LoadOptions{})
	enum := migration.ReasonUnmappedEnum

	// SR-379 c:5774cc0e projects: enabled flag, public for 10 and private for 50, reporting defaults.
	projects := fixture.text(t, `SELECT string_agg(concat_ws(':', p.legacy_project_id, p.enabled, p.is_public, p.initial_status,
		p.initial_resolution, p.initial_visibility, COALESCE(parent.legacy_project_id::text, '-')), ' ' ORDER BY p.legacy_project_id)
		FROM @.projects p LEFT JOIN @.projects parent ON parent.id=p.parent_project_id`)
	if projects != "761:true:true:new:open:public:- 762:true:false:new:open:public:761 766:false:true:new:open:public:761" {
		t.Fatalf("SR-379 c:5774cc0e projects %s", projects)
	}
	expectException(t, fixture, "projects", "767", enum)
	// SR-379 c:5774cc0e categories: enabled for 1, disabled for 0, copies by inheritance and for the disabled project's issues.
	categories := fixture.text(t, `SELECT string_agg(c.name || '@' || p.legacy_project_id || ':' || c.enabled, ', ' ORDER BY c.name, p.legacy_project_id)
		FROM @.project_categories c JOIN @.projects p ON p.id=c.project_id`)
	if categories != "Child disabled category@762:false, General@761:true, General@762:true, General@766:true, Parent category@761:true, Parent category@762:true, Synthetic private category@766:true" {
		t.Fatalf("SR-379 c:5774cc0e categories %s", categories)
	}
	expectException(t, fixture, "categories", "8013", enum)
	issueCategory := fixture.text(t, `SELECT string_agg(i.legacy_issue_id || '=' || c.name || '@' || p.legacy_project_id, ' ' ORDER BY i.legacy_issue_id)
		FROM @.issues i JOIN @.project_categories c ON c.id=i.category_id JOIN @.projects p ON p.id=c.project_id`)
	if issueCategory != "8701=General@761 8702=Parent category@762 8703=General@766 8704=Synthetic private category@766 8705=Child disabled category@762 8706=Parent category@761" {
		t.Fatalf("SR-379 c:5774cc0e issue categories %s", issueCategory)
	}
	report := fixture.report(t, bundle)
	assertCountsAddUp(t, report, bundle.Manifest)
	for _, group := range report.Groups {
		// SR-379 c:5774cc0e a source category counts once, as loaded when its own row or a copy is written.
		if group.Group == "categories" && (group.Manifest != 5 || group.Loaded != 4 || group.Held != 1) {
			t.Fatalf("SR-379 c:5774cc0e categories report %+v", group)
		}
	}
	if report.CategoryCopies != 5 {
		t.Fatalf("SR-379 c:5774cc0e %d category copies, want 5", report.CategoryCopies)
	}
	// SR-379 c:5774cc0e memberships keep the legacy access level as role level.
	members := fixture.text(t, `SELECT string_agg(p.legacy_project_id || ':' || m.actor_id || ':' || m.role_level, ' ' ORDER BY p.legacy_project_id, m.actor_id)
		FROM @.project_members m JOIN @.projects p ON p.id=m.project_id`)
	if members != "761:actor-7401:10 761:actor-7402:25 761:actor-7404:40 761:actor-7405:55 761:actor-7406:70 762:actor-7401:90" {
		t.Fatalf("SR-379 c:5774cc0e memberships %s", members)
	}
	expectException(t, fixture, "memberships", "762:7402", enum)
	// SR-379 c:5774cc0e notes: public for 10, private for 50, legacy number, creation time.
	notes := fixture.text(t, `SELECT string_agg(concat_ws(':', legacy_note_id, visibility, source_instance, source_note_id,
		extract(epoch FROM created_at)::bigint), ' ' ORDER BY legacy_note_id) FROM @.issue_notes`)
	if notes != "8721:public:"+sourceInstance+":8721:1735718721 8722:private:"+sourceInstance+":8722:1735718722" {
		t.Fatalf("SR-379 c:5774cc0e notes %s", notes)
	}
	expectException(t, fixture, "notes", "8723", enum)
	// SR-379 c:5774cc0e history: time from date_modified, issue_created for 1, constant names otherwise;
	// note and file events load with their note (plan review resolution).
	history := fixture.text(t, `SELECT string_agg(event_type || ':' || extract(epoch FROM created_at)::bigint, ' ' ORDER BY created_at) FROM @.issue_history`)
	if history != "issue_created:1735728731 normal_type:1735728732 description_updated:1735728733 plugin_history:1735728739" {
		t.Fatalf("SR-379 c:5774cc0e issue history %s", history)
	}
	noteActivity := fixture.text(t, `SELECT string_agg(a.event_type || '@' || n.legacy_note_id || ':' || extract(epoch FROM a.created_at)::bigint, ' ' ORDER BY a.created_at)
		FROM @.issue_note_activity a JOIN @.issue_notes n ON n.id=a.note_id`)
	if noteActivity != "bugnote_added@8721:1735728734 bugnote_state_changed@8722:1735728735" {
		t.Fatalf("SR-379 c:5774cc0e note activity %s", noteActivity)
	}
	fileActivity := fixture.text(t, `SELECT string_agg(a.event_type || '@' || COALESCE(n.legacy_note_id::text, 'issue'), ' ' ORDER BY a.created_at)
		FROM @.issue_attachment_activity a LEFT JOIN @.issue_notes n ON n.id=a.note_id`)
	if fileActivity != "file_added@issue file_deleted@8721" {
		t.Fatalf("SR-379 c:5774cc0e attachment activity %s", fileActivity)
	}
	expectException(t, fixture, "history", "8737", migration.ReasonViewerDependent)
	expectException(t, fixture, "history", "8738", migration.ReasonViewerDependent)
	expectException(t, fixture, "history", "8740", migration.ReasonMissingReference)
	// SR-379 c:5774cc0e an undefined history type holds its issue with it.
	expectException(t, fixture, "issues", "8707", enum)
	expectException(t, fixture, "history", "8742", enum)
	// SR-379 c:5774cc0e relationships keep their legacy type 0 to 4.
	relationships := fixture.text(t, `SELECT string_agg(s.legacy_issue_id || '>' || d.legacy_issue_id || ':' || r.relationship_type, ' ' ORDER BY r.relationship_type)
		FROM @.issue_relationships r JOIN @.issues s ON s.id=r.source_issue_id JOIN @.issues d ON d.id=r.target_issue_id`)
	if relationships != "8701>8702:0 8702>8701:1 8701>8706:2 8706>8701:3 8701>8703:4" {
		t.Fatalf("SR-379 c:5774cc0e relationships %s", relationships)
	}
	expectException(t, fixture, "relationships", "8446", enum)
	expectException(t, fixture, "relationships", "8447", migration.ReasonSelfRelationship)
}
