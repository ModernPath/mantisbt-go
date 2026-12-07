"""Compare assignment through the Go Inspector with the pinned MantisBT capture."""

import argparse
from copy import deepcopy
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch
from urllib.parse import urlencode

from playwright.sync_api import expect, sync_playwright

import note_journey as journey
import projects


LEGACY_REFERENCE = "3c2f93d64fee9783154415b1aee99f733818601e"
LEGACY_CAPTURE_DIGEST = "c25efceb765deb4b3ac8f90ac66ef5623acd3adc7057a414eec8723ed6b0a5eb"
CAPTURE_PATH = (
    Path(__file__).resolve().parents[1] / "parity" / "testdata"
    / "issue-assignment" / "legacy-assignment-readback.json"
)
ISSUE = "94200000-0000-4000-8000-000000000701"
SPLIT_ISSUE = "94200000-0000-4000-8000-000000000702"
MANAGER = "fixture-assignment-reviewer"
HANDLER = "fixture-assignment-handler"
PEER = "fixture-assignment-peer"
ASSIGNER = "fixture-assignment-developer"
USERNAMES = {
    MANAGER: "fixture_reviewer",
    HANDLER: "demo_reporter",
    PEER: "fixture_peer",
    ASSIGNER: "fixture_assigner",
}
VISIBLE_HANDLER = "browser.refreshed_visible_handler"


class CaptureMismatch(AssertionError):
    def __init__(self, differences):
        self.differences = differences
        super().__init__(f"Legacy assignment replay mismatch: {differences}")


def load_capture():
    payload = CAPTURE_PATH.read_bytes()
    if sha256(payload).hexdigest() != LEGACY_CAPTURE_DIGEST:
        raise ValueError(f"Observation differs from the agreed UR-154-0 capture: {CAPTURE_PATH}")
    capture = json.loads(payload)
    if capture["legacy_reference"] != LEGACY_REFERENCE or capture["issue_id"] != 701:
        raise ValueError("Unexpected assignment capture revision or issue")
    return capture


def compare_capture(capture, actual):
    browser = capture["browser"]
    database = capture["database"]
    expected = {
        # MantisBT redirects on form submit; Go acknowledges PATCH before refreshing the Inspector.
        "browser.assignment_succeeded": browser["assignment_http"] == 302,
        "browser.ineligible_handler_not_in_selector": browser["ineligible_handler_not_in_selector"],
        "browser.peer_assignment_control_absent": browser["peer_assignment_control_absent"],
        "browser.post_save_visible_handler": browser["redirect_visible_handler"],
        "browser.refreshed_issue_http": browser["refreshed_issue_http"],
        VISIBLE_HANDLER: browser["refreshed_visible_handler"],
        "database.assignment_history_actor": database["assignment_history_actor"],
        "database.assignment_history_handler": database["assignment_history_handler"],
        "database.automatic_assigned_status": database["automatic_assigned_status"],
        "database.stored_handler": database["stored_handler"],
    }
    differences = {
        field: {"expected": value, "actual": actual[field]}
        for field, value in expected.items()
        if actual[field] != value
    }
    if differences:
        raise CaptureMismatch(differences)


original_prepare_server = projects.prepare_server


def prepare_assignment_server(directory, password):
    binary, accounts, cert, key = original_prepare_server(directory, password)
    pilot, = json.loads(accounts.read_text())
    accounts.write_text(json.dumps([
        {**pilot, "id": actor, "username": username, "display_name": username}
        for actor, username in USERNAMES.items()
    ]))
    return binary, accounts, cert, key


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{MANAGER}', 70),
               ('{projects.PUBLIC_PROJECT}', '{HANDLER}', 55),
               ('{projects.PUBLIC_PROJECT}', '{PEER}', 25),
               ('{projects.PUBLIC_PROJECT}', '{ASSIGNER}', 55);
        INSERT INTO project_issue_write_policies (project_id, update_threshold, assign_threshold)
        VALUES ('{projects.PUBLIC_PROJECT}', 70, 55);
        INSERT INTO issues (
            id, legacy_issue_id, project_id, category_id, reporter_id, summary,
            description, steps, additional_information, status, legacy_status, resolution, visibility
        ) VALUES (
            '{ISSUE}', 701, '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{HANDLER}',
            'Pinned assignment fixture', 'Assignment readback', '', '', 'new', 10, 'open', 'public'
        ), (
            '{SPLIT_ISSUE}', NULL, '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{HANDLER}',
            'Assignment-only fixture', 'Separate permission check', '', '', 'new', NULL, 'open', 'public'
        );
    """)


def assignment_snapshot(dsn, schema, issue):
    payload = projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'stored_handler', i.assignee_id,
            'automatic_assigned_status', i.legacy_status,
            'workspace_status', i.status,
            'revision', i.write_revision,
            'assignments', (SELECT COALESCE(jsonb_agg(jsonb_build_array(
                c.actor_id, f.edited_value, c.revision
            ) ORDER BY c.revision), '[]'::jsonb) FROM {schema}.issue_changes c
            JOIN {schema}.issue_change_fields f ON f.change_id = c.id
            WHERE c.issue_id = i.id AND f.field_key = 'assignee'),
            'activity_actors', (SELECT COALESCE(jsonb_agg(h.actor_id ORDER BY h.id), '[]'::jsonb)
            FROM {schema}.issue_history h WHERE h.issue_id = i.id AND h.event_type = 'issue_edited')
        ) FROM {schema}.issues i WHERE i.id = '{issue}';
    """)
    return json.loads(payload)


def open_issue(page, base, issue, title):
    issue_url = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": issue})
    response = page.goto(issue_url)
    assert response.status == 200
    expect(page.locator("#issue-inspector").get_by_role("heading", name=title, exact=True)).to_be_visible()


def submit_assignment(page, base, issue):
    form = page.locator("#issue-assignment-form")
    expect(form).to_be_visible()
    cell = page.locator("#issue-inspector dd[data-issue-assignee]")
    expect(cell).to_have_attribute("data-issue-assignee", "")
    select = form.locator("#issue-assignee")
    expect(select).to_have_value("")
    ineligible_absent = select.locator(f'option[value="{PEER}"]').count() == 0
    select.select_option(HANDLER)
    endpoint = f"{base}/workspace/api/issues/{issue}"
    with page.expect_response(lambda response: response.url == endpoint and response.request.method == "PATCH") as submitted:
        form.get_by_role("button", name="Save assignment", exact=True).click()
    assert submitted.value.status == 200, f"assignment PATCH returned {submitted.value.status}"
    expect(cell).to_have_attribute("data-issue-assignee", HANDLER)
    visible_handler = cell.inner_text()
    refreshed = page.reload()
    expect(cell).to_have_attribute("data-issue-assignee", HANDLER)
    return submitted.value.status, ineligible_absent, visible_handler, refreshed.status, cell.inner_text()


def assert_assignment_snapshot(dsn, schema, issue):
    snapshot = assignment_snapshot(dsn, schema, issue)
    assert len(snapshot["assignments"]) == 1, snapshot
    (actor, handler, revision), = snapshot["assignments"]
    assert snapshot["activity_actors"] == [actor], snapshot
    assert snapshot["workspace_status"] == "in-progress", snapshot
    assert snapshot["revision"] == revision == 2, snapshot
    return {
        "database.assignment_history_actor": USERNAMES[actor],
        "database.assignment_history_handler": USERNAMES[handler],
        "database.automatic_assigned_status": snapshot["automatic_assigned_status"],
        "database.stored_handler": USERNAMES[snapshot["stored_handler"]],
    }


def observe_target(manager, peer, base, password, dsn, schema):
    title = "Pinned assignment fixture"
    journey.sign_in(peer, base, password, USERNAMES[PEER], USERNAMES[PEER])
    open_issue(peer, base, ISSUE, title)
    peer_assignment_absent = peer.locator("#issue-assignment-form").count() == 0
    journey.sign_in(manager, base, password, USERNAMES[MANAGER], USERNAMES[MANAGER])
    open_issue(manager, base, ISSUE, title)
    status, ineligible_absent, visible, refresh_status, refreshed_visible = submit_assignment(manager, base, ISSUE)
    return {
        "browser.assignment_succeeded": status == 200,
        "browser.ineligible_handler_not_in_selector": ineligible_absent,
        "browser.peer_assignment_control_absent": peer_assignment_absent,
        "browser.post_save_visible_handler": visible,
        "browser.refreshed_issue_http": refresh_status,
        VISIBLE_HANDLER: refreshed_visible,
        **assert_assignment_snapshot(dsn, schema, ISSUE),
    }


# A1 criterion 93fe5ba9-9868-50fe-afc3-9f2c1b5f5fc0,
# TestCase 5266ccc5-b62d-47fe-954a-a9ad88ac323d.
def test_issue_assignment_replay(manager, peer, base, password, dsn, schema, capture):
    compare_capture(capture, observe_target(manager, peer, base, password, dsn, schema))


def test_issue_assignment_replay_break(manager, peer, base, password, dsn, schema, capture):
    actual = observe_target(manager, peer, base, password, dsn, schema)
    compare_capture(capture, actual)
    altered = deepcopy(capture)
    altered["browser"]["refreshed_visible_handler"] = USERNAMES[PEER]
    try:
        compare_capture(altered, actual)
    except CaptureMismatch as mismatch:
        if mismatch.differences == {VISIBLE_HANDLER: {"expected": USERNAMES[PEER], "actual": USERNAMES[HANDLER]}}:
            return
        raise
    raise AssertionError("Assignment replay accepted a capture with the wrong refreshed handler")


def test_assignment_only_threshold(assigner, base, password, dsn, schema):
    journey.sign_in(assigner, base, password, USERNAMES[ASSIGNER], USERNAMES[ASSIGNER])
    open_issue(assigner, base, SPLIT_ISSUE, "Assignment-only fixture")
    expect(assigner.locator("#issue-edit-form")).to_have_count(0)
    status, ineligible_absent, visible, refresh_status, refreshed_visible = submit_assignment(assigner, base, SPLIT_ISSUE)
    assert (status, ineligible_absent, visible, refresh_status, refreshed_visible) == (
        200, True, USERNAMES[HANDLER], 200, USERNAMES[HANDLER],
    )
    snapshot = assert_assignment_snapshot(dsn, schema, SPLIT_ISSUE)
    assert snapshot == {
        "database.assignment_history_actor": USERNAMES[ASSIGNER],
        "database.assignment_history_handler": USERNAMES[HANDLER],
        "database.automatic_assigned_status": 50,
        "database.stored_handler": USERNAMES[HANDLER],
    }, snapshot
    expect(assigner.locator("#issue-edit-form")).to_have_count(0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    case = parser.add_mutually_exclusive_group()
    case.add_argument("--break-expectation", choices=("visible-handler",))
    case.add_argument("--split-threshold", action="store_true", help="Run the supplemental Go-only permission case")
    args = parser.parse_args()
    capture = None if args.split_threshold else load_capture()
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-assignment-replay-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", prepare_assignment_server),
    ):
        seed(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                actor = browser.new_context(ignore_https_errors=True).new_page()
                if args.split_threshold:
                    test_assignment_only_threshold(actor, base, password, dsn, schema)
                else:
                    peer = browser.new_context(ignore_https_errors=True).new_page()
                    test = test_issue_assignment_replay_break if args.break_expectation else test_issue_assignment_replay
                    test(actor, peer, base, password, dsn, schema, capture)
            finally:
                browser.close()
    if args.split_threshold:
        print("The assignment-only Inspector can assign with the independent project permission.")
    elif args.break_expectation:
        print("Assignment replay detected the changed refreshed handler in the pinned observation.")
    else:
        print("Pinned assignment replay matched visible, stored and attributed handler readback.")


if __name__ == "__main__":
    main()
