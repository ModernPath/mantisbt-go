"""Exercise the normal Inspector editor and compare retained legacy editing outcomes."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch

from playwright.sync_api import expect, sync_playwright

import issue_assignment_replay as assignment
import note_journey as journey
import projects


LEGACY_CAPTURE_DIGEST = "fb8427f31b076a2603ed2730cbc336d1409bc68ed454ba3f4e76fe2850e17d94"
CAPTURE_PATH = (
    Path(__file__).resolve().parents[1] / "parity" / "testdata"
    / "issue-edit" / "legacy-edit-observation.json"
)
EDIT_ISSUE = "94210000-0000-4000-8000-000000000701"
STALE_ISSUE = "94210000-0000-4000-8000-000000000702"
INITIAL_SUMMARY = "Quartz synchronizes the workspace"
INITIAL_DESCRIPTION = "Synthetic reference queue fixture"
INITIAL_PRIORITY = 30
# Exact values from the fixture in the scoped legacy browser capture. That capture
# records their combined successful assertion as a boolean, not as the values.
EDIT_SUMMARY = "Synthetic browser issue edit"
EDIT_DESCRIPTION = "Updated browser description on the same issue."
EDIT_PRIORITY = 40
STALE_SUMMARY = "Stale edit should never be stored"
STALE_DESCRIPTION = "Unsaved competing text"
SAVE_BREAK = "visible-summary"
STALE_BREAK = "stale-state"


class EditCaptureMismatch(AssertionError):
    def __init__(self, differences):
        self.differences = differences
        super().__init__(f"Legacy issue edit replay mismatch: {differences}")


def load_capture():
    payload = CAPTURE_PATH.read_bytes()
    if sha256(payload).hexdigest() != LEGACY_CAPTURE_DIGEST:
        raise ValueError(f"Observation differs from the agreed UR-149-0 capture: {CAPTURE_PATH}")
    capture = json.loads(payload)
    if capture["legacy_reference"] != assignment.LEGACY_REFERENCE:
        raise ValueError("Unexpected issue edit capture revision")
    return capture


def project_capture(capture, case):
    browser = capture["browser"]
    if case == "b1":
        return {
            # Legacy POST redirects after saving; Go PATCH returns success before refreshing.
            "browser.edit_succeeded": browser["editable_issue_update_http"] == 302,
            "browser.saved_summary_description_priority_and_history": browser["saved_summary_description_priority_and_history"],
            "browser.refreshed_summary": EDIT_SUMMARY,
            "browser.refreshed_description": EDIT_DESCRIPTION,
            "browser.refreshed_priority": EDIT_PRIORITY,
            "database.summary": EDIT_SUMMARY,
            "database.description": EDIT_DESCRIPTION,
            "database.priority": EDIT_PRIORITY,
        }
    return {
        # Legacy reports its stale form as 400; Go exposes an explicit 409 conflict.
        "browser.stale_save_refused": browser["stale_form_http"] == 400,
        "database.stale_write_left_row_and_history_unchanged": browser["stale_write_left_row_and_history_unchanged"],
    }


def compare_capture(expected, actual):
    if expected.keys() != actual.keys():
        raise EditCaptureMismatch({"observation_fields": {
            "expected": sorted(expected), "actual": sorted(actual),
        }})
    differences = {
        key: {"expected": value, "actual": actual[key]}
        for key, value in expected.items() if actual[key] != value
    }
    if differences:
        raise EditCaptureMismatch(differences)


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{assignment.MANAGER}', 70),
               ('{projects.PUBLIC_PROJECT}', '{assignment.HANDLER}', 55);
        INSERT INTO issues (
            id, legacy_issue_id, project_id, category_id, reporter_id, summary,
            description, steps, additional_information, priority, status, legacy_status,
            resolution, visibility, created_at, updated_at
        )
        SELECT id, legacy_id, '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{assignment.HANDLER}',
               '{INITIAL_SUMMARY}', '{INITIAL_DESCRIPTION}', 'Retained steps', 'Retained context',
               {INITIAL_PRIORITY}, 'new', 10, 'open', 'public', '2025-01-01 UTC', '2025-01-01 UTC'
        FROM (VALUES ('{EDIT_ISSUE}'::uuid, 701), ('{STALE_ISSUE}'::uuid, 707)) AS fixture(id, legacy_id);
    """)


def snapshot(dsn, schema, issue):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'row', to_jsonb(i),
            'advanced_timestamp', i.updated_at > i.created_at,
            'changes', (SELECT COALESCE(jsonb_agg(to_jsonb(c) ORDER BY c.revision), '[]'::jsonb)
                        FROM {schema}.issue_changes c WHERE c.issue_id = i.id),
            'fields', (SELECT COALESCE(jsonb_agg(to_jsonb(f) ORDER BY c.revision, f.field_key), '[]'::jsonb)
                       FROM {schema}.issue_change_fields f JOIN {schema}.issue_changes c ON f.change_id = c.id
                       WHERE c.issue_id = i.id),
            'protected_revisions', (SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.field_key, r.version), '[]'::jsonb)
                                    FROM {schema}.issue_field_revisions r WHERE r.issue_id = i.id),
            'history', (SELECT COALESCE(jsonb_agg(to_jsonb(h) ORDER BY h.id), '[]'::jsonb)
                        FROM {schema}.issue_history h WHERE h.issue_id = i.id)
        ) FROM {schema}.issues i WHERE i.id = '{issue}';
    """))


def sign_in(page, base, password, actor):
    username = assignment.USERNAMES[actor]
    journey.sign_in(page, base, password, username, username)


def edit_form(page):
    return page.locator("#issue-inspector #issue-edit-form")


def submit_edit(page, base, issue, summary, description, priority):
    form = edit_form(page)
    form.get_by_label("Summary", exact=True).fill(summary)
    form.get_by_label("Description", exact=True).fill(description)
    form.get_by_label("Priority", exact=True).fill(str(priority))
    endpoint = f"{base}/workspace/api/issues/{issue}"
    with page.expect_response(lambda response: response.url == endpoint and response.request.method == "PATCH") as submitted:
        form.get_by_role("button", name="Save issue", exact=True).click()
    return submitted.value


def refreshed_values(page):
    inspector = page.locator("#issue-inspector")
    form = edit_form(page)
    expect(form).to_have_attribute("data-revision", "2")
    assert form.get_by_label("Summary", exact=True).input_value() == inspector.locator("h2").inner_text()
    heading = inspector.get_by_role("heading", name="Description", exact=True)
    description = heading.locator("xpath=following-sibling::div[1]").inner_text()
    assert form.get_by_label("Description", exact=True).input_value() == description
    priority = int(inspector.locator("dd[data-issue-priority]").inner_text())
    assert int(form.get_by_label("Priority", exact=True).input_value()) == priority
    return {
        "browser.refreshed_summary": inspector.locator("h2").inner_text(),
        "browser.refreshed_description": description,
        "browser.refreshed_priority": priority,
    }


def assert_committed_change(saved):
    row = saved["row"]
    assert (row["steps"], row["additional_information"], row["status"], row["assignee_id"]) == (
        "Retained steps", "Retained context", "new", None,
    ), row
    assert row["write_revision"] == 2 and saved["advanced_timestamp"], saved
    change, = saved["changes"]
    assert (change["revision"], change["actor_id"]) == (2, assignment.MANAGER), change
    activity, = saved["history"]
    assert (activity["event_type"], activity["actor_id"]) == ("issue_edited", assignment.MANAGER), activity
    assert activity["created_at"] == change["occurred_at"] == row["updated_at"], saved
    assert {field["field_key"]: (field["previous_value"], field["edited_value"]) for field in saved["fields"]} == {
        "priority": (INITIAL_PRIORITY, EDIT_PRIORITY), "summary": (INITIAL_SUMMARY, EDIT_SUMMARY),
    }, saved["fields"]
    assert all(field["change_id"] == change["id"] for field in saved["fields"]), saved["fields"]
    before, after = saved["protected_revisions"]
    assert (before["field_key"], before["version"], before["body"]) == (
        "description", 1, INITIAL_DESCRIPTION,
    ), before
    assert (after["field_key"], after["version"], after["body"], after["actor_id"], after["change_id"]) == (
        "description", 2, EDIT_DESCRIPTION, assignment.MANAGER, change["id"],
    ), after
    return {f"database.{key}": row[key] for key in ("summary", "description", "priority")}


def observe_success(manager, base, password, dsn, schema):
    sign_in(manager, base, password, assignment.MANAGER)
    assignment.open_issue(manager, base, EDIT_ISSUE, INITIAL_SUMMARY)
    expect(edit_form(manager)).to_have_attribute("data-revision", "1")
    workspace_url = manager.url
    response = submit_edit(manager, base, EDIT_ISSUE, EDIT_SUMMARY, EDIT_DESCRIPTION, EDIT_PRIORITY)
    assert response.status == 200, f"edit PATCH returned {response.status}"
    expect(manager).to_have_url(workspace_url)
    activity = manager.locator('#issue-inspector [data-history-type="issue_edited"]')
    expect(activity).to_have_count(1)
    expect(activity).to_contain_text(assignment.USERNAMES[assignment.MANAGER])
    return {
        "browser.edit_succeeded": response.status == 200,
        "browser.saved_summary_description_priority_and_history": True,
        **refreshed_values(manager),
        **assert_committed_change(snapshot(dsn, schema, EDIT_ISSUE)),
    }


def observe_stale(manager, competing_editor, base, password, dsn, schema):
    sign_in(competing_editor, base, password, assignment.HANDLER)
    assignment.open_issue(competing_editor, base, STALE_ISSUE, INITIAL_SUMMARY)
    stale = edit_form(competing_editor)
    expect(stale).to_have_attribute("data-revision", "1")
    workspace_url = competing_editor.url

    sign_in(manager, base, password, assignment.MANAGER)
    assignment.open_issue(manager, base, STALE_ISSUE, INITIAL_SUMMARY)
    winner = submit_edit(manager, base, STALE_ISSUE, EDIT_SUMMARY, EDIT_DESCRIPTION, EDIT_PRIORITY)
    assert winner.status == 200
    expect(edit_form(manager)).to_have_attribute("data-revision", "2")
    committed = snapshot(dsn, schema, STALE_ISSUE)
    assert assert_committed_change(committed) == {
        "database.summary": EDIT_SUMMARY,
        "database.description": EDIT_DESCRIPTION,
        "database.priority": EDIT_PRIORITY,
    }

    reply = submit_edit(competing_editor, base, STALE_ISSUE, STALE_SUMMARY, STALE_DESCRIPTION, 50)
    assert reply.status == 409 and reply.json() == {"error": "issue_edit_stale"}, reply.status
    expect(competing_editor).to_have_url(workspace_url)
    expect(stale).to_have_attribute("data-revision", "1")
    expect(stale.get_by_role("alert")).to_have_text(
        "This issue changed while you were editing. Reload the issue before saving."
    )
    expect(stale.get_by_label("Summary", exact=True)).to_have_value(STALE_SUMMARY)
    expect(stale.get_by_label("Description", exact=True)).to_have_value(STALE_DESCRIPTION)
    expect(stale.get_by_label("Priority", exact=True)).to_have_value("50")
    after_stale = snapshot(dsn, schema, STALE_ISSUE)
    assert after_stale == committed, "stale submission changed the stored row, revision or audit"

    reload_link = stale.get_by_role("link", name="Reload issue", exact=True)
    expect(reload_link).to_be_visible()
    with competing_editor.expect_response(lambda response: response.url == workspace_url and response.request.method == "GET") as reloaded:
        reload_link.click()
    assert reloaded.value.status == 200
    expect(competing_editor).to_have_url(workspace_url)
    assert refreshed_values(competing_editor) == {
        "browser.refreshed_summary": EDIT_SUMMARY,
        "browser.refreshed_description": EDIT_DESCRIPTION,
        "browser.refreshed_priority": EDIT_PRIORITY,
    }
    assert snapshot(dsn, schema, STALE_ISSUE) == committed, "reload modified the committed snapshot"
    return {
        "browser.stale_save_refused": reply.status == 409,
        "database.stale_write_left_row_and_history_unchanged": after_stale == committed,
    }


# B1 criterion 8f1a4c66-2d1e-557a-9e26-45f0b6bbd9f6,
# TestCase 3e5b9629-409f-4d51-8a52-2b599e2a5d3f.
def test_issue_edit_replay(manager, base, password, dsn, schema, capture):
    compare_capture(project_capture(capture, "b1"), observe_success(manager, base, password, dsn, schema))


# B2 criterion 433a2570-8110-5289-bb39-a8cc28deef50,
# TestCase 41ae233a-5ec5-469c-9d91-f7adadfb3e3c.
def test_stale_issue_edit_replay(manager, competing_editor, base, password, dsn, schema, capture):
    compare_capture(project_capture(capture, "b2"), observe_stale(manager, competing_editor, base, password, dsn, schema))


def assert_break(expected, actual, field, altered_value):
    compare_capture(expected, actual)
    altered = dict(expected)
    altered[field] = altered_value
    try:
        compare_capture(altered, actual)
    except EditCaptureMismatch as mismatch:
        if mismatch.differences == {field: {"expected": altered_value, "actual": expected[field]}}:
            return
        raise
    raise AssertionError(f"Edit comparison accepted an altered pinned observation at {field}")



# B1 break TestCase ecd76823-04ec-4230-a21f-577a3606df0c.
def test_issue_edit_replay_break(manager, base, password, dsn, schema, capture):
    actual = observe_success(manager, base, password, dsn, schema)
    assert_break(project_capture(capture, "b1"), actual, "browser.refreshed_summary", "Altered legacy summary")


# B2 break TestCase faf8c526-07b0-446b-872f-f0543b67eea2.
def test_stale_issue_edit_replay_break(manager, competing_editor, base, password, dsn, schema, capture):
    actual = observe_stale(manager, competing_editor, base, password, dsn, schema)
    assert_break(project_capture(capture, "b2"), actual, "database.stale_write_left_row_and_history_unchanged", False)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", choices=("b1", "b2"), help="Run a single issue edit scenario")
    parser.add_argument("--break-expectation", choices=(SAVE_BREAK, STALE_BREAK))
    args = parser.parse_args()
    break_case = {SAVE_BREAK: "b1", STALE_BREAK: "b2"}.get(args.break_expectation)
    if break_case and args.case not in (None, break_case):
        parser.error("The break expectation must match the requested case")
    selected_case = args.case or break_case
    cases = (selected_case,) if selected_case else ("b1", "b2")
    capture = load_capture()
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-edit-replay-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", assignment.prepare_assignment_server),
    ):
        seed(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                for case in cases:
                    manager = browser.new_context(ignore_https_errors=True).new_page()
                    competing = browser.new_context(ignore_https_errors=True).new_page() if case == "b2" else None
                    if case == "b1":
                        test = test_issue_edit_replay_break if args.break_expectation else test_issue_edit_replay
                        test(manager, base, password, dsn, schema, capture)
                    else:
                        test = test_stale_issue_edit_replay_break if args.break_expectation else test_stale_issue_edit_replay
                        test(manager, competing, base, password, dsn, schema, capture)
            finally:
                browser.close()
    if args.break_expectation:
        print(f"Issue edit replay detected the changed {args.break_expectation} observation.")
    else:
        print(f"Pinned issue edit replay matched scoped browser and stored observations for {', '.join(cases)}.")


if __name__ == "__main__":
    main()
