"""Compare ordinary Inspector status and Reopen outcomes with pinned MantisBT."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch
from urllib.parse import urlencode

from playwright.sync_api import expect, sync_playwright

import issue_assignment_replay as assignment
import note_journey as journey
import projects


CAPTURE_PATH = (
    Path(__file__).resolve().parents[1] / "parity" / "testdata"
    / "issue-lifecycle" / "legacy-inspector-status-observation.json"
)
CAPTURE_DIGEST = "65fec5a9f2c31d06ee0ce5b62f0784aa375c9db4fe099fbc9fc93cfdaf3eb56d"
FEEDBACK_ISSUE = "94300000-0000-4000-8000-000000000701"
REOPEN_ISSUE = "94300000-0000-4000-8000-000000000703"
AUDITED_STATUS_CODES = {"new": 10, "feedback": 20, "resolved": 80}


def load_capture():
    payload = CAPTURE_PATH.read_bytes()
    if sha256(payload).hexdigest() != CAPTURE_DIGEST:
        raise ValueError(f"Observation differs from the agreed issue lifecycle capture: {CAPTURE_PATH}")
    capture = json.loads(payload)
    if capture["legacy_reference"] != assignment.LEGACY_REFERENCE:
        raise ValueError("Unexpected issue lifecycle capture revision")
    first, second = capture["source_sha256"].values()
    if first != second:
        raise ValueError("The two legacy workflow observations differ")
    return capture


def compare_capture(case, expected, actual):
    differences = {
        key: {"expected": expected.get(key), "actual": actual.get(key)}
        for key in expected.keys() | actual.keys() if expected.get(key) != actual.get(key)
    }
    if differences:
        raise AssertionError(f"Legacy issue {case} replay mismatch: {differences}")


def issue_state(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_array(status,legacy_status,resolution,legacy_resolution,write_revision)
        FROM {schema}.issues WHERE id='{assignment.ISSUE}';
    """))


def apply_action(page, label, expected_status=200):
    form = page.locator("#issue-lifecycle-form")
    form.get_by_label("Available action").select_option(label=label)
    with page.expect_response(lambda response: response.request.method == "PATCH" and response.url.endswith("/status")) as changed:
        form.get_by_role("button", name="Apply status change").click()
    assert changed.value.status == expected_status, changed.value.text()
    return changed.value


def seed_comparison(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE project_issue_write_policies
        SET workflow='{{"10":[20],"20":[80],"80":[20,90],"90":[20]}}',
            lifecycle='{{"reopen_status":20,"reopen_resolution":30,"allow_reporter_reopen":true}}'
        WHERE project_id='{projects.PUBLIC_PROJECT}';
        UPDATE project_members SET role_level=25
        WHERE project_id='{projects.PUBLIC_PROJECT}' AND actor_id='{assignment.HANDLER}';
        INSERT INTO issues (
            id,project_id,category_id,reporter_id,summary,description,steps,additional_information,
            status,legacy_status,resolution,legacy_resolution,visibility
        ) VALUES
            ('{FEEDBACK_ISSUE}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','{assignment.PEER}',
                'Configured Feedback comparison','Workflow capture','','','new',10,'open',10,'public'),
            ('{REOPEN_ISSUE}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','{assignment.HANDLER}',
                'Reporter Reopen comparison','Workflow capture','','','resolved',80,'fixed',20,'public');
    """)


def comparison_state(dsn, schema, issue):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'row', to_jsonb(i),
            'activity', (SELECT COALESCE(jsonb_agg(to_jsonb(h) ORDER BY h.id), '[]'::jsonb)
                FROM {schema}.issue_history h WHERE h.issue_id=i.id),
            'changes', (SELECT COALESCE(jsonb_agg(
                jsonb_build_object('from',f.previous_value,'to',f.edited_value,'revision',c.revision,
                    'actor',c.actor_id,'time',c.occurred_at,'event',e.event_kind)
                ORDER BY c.revision), '[]'::jsonb)
                FROM {schema}.issue_changes c JOIN {schema}.issue_change_fields f ON f.change_id=c.id
                JOIN {schema}.issue_lifecycle_events e ON e.change_id=c.id
                WHERE c.issue_id=i.id AND f.field_key='status')
        ) FROM {schema}.issues i WHERE id='{issue}';
    """))


def observed_history(state, event):
    activity, = state["activity"]
    change, = state["changes"]
    assert change["revision"] == state["row"]["write_revision"] == 2, state
    assert activity["event_type"] == change["event"] == event, state
    assert activity["actor_id"] == change["actor"], state
    assert activity["created_at"] == change["time"] == state["row"]["updated_at"], state
    return {
        "actor": assignment.USERNAMES[change["actor"]],
        "from": AUDITED_STATUS_CODES[change["from"]],
        "to": AUDITED_STATUS_CODES[change["to"]],
    }


def compare_feedback(capture, manager, base, dsn, schema, break_case):
    assignment.open_issue(manager, base, FEEDBACK_ISSUE, "Configured Feedback comparison")
    form = manager.locator("#issue-lifecycle-form")
    expect(form).to_be_visible()
    options = [
        int(option.get_attribute("value"))
        for option in form.locator("option[data-action]").all()
    ]
    response = apply_action(manager, "Change status to feedback")
    assert response.request.post_data_json["action"] == "change_status"
    assert response.request.post_data_json["status"] == 20
    activity = manager.locator('#issue-inspector [data-history-type="issue_status_changed"]')
    expect(activity).to_contain_text(assignment.USERNAMES[assignment.MANAGER])
    assert manager.reload().status == 200
    expect(activity).to_contain_text(assignment.USERNAMES[assignment.MANAGER])
    current = comparison_state(dsn, schema, FEEDBACK_ISSUE)
    actual = {
        "status_options": options,
        "succeeded": response.status == 200,
        "visible_status": manager.locator("#issue-inspector dd[data-issue-status]").inner_text(),
        "stored_status": current["row"]["legacy_status"],
        "history": observed_history(current, "issue_status_changed"),
    }
    expected = {
        "status_options": capture["status_options"],
        # MantisBT POST redirects while Go PATCH acknowledges and reloads.
        "succeeded": capture["ordinary_transition"]["submit_http"] == 302,
        "visible_status": capture["ordinary_transition"]["shown"],
        "stored_status": capture["ordinary_transition"]["status"],
        "history": capture["ordinary_status_history"],
    }
    if break_case == "feedback":
        actual["stored_status"] = 50
    compare_capture("Feedback", expected, actual)
    print("Configured Feedback comparison passed (legacy POST 302, Go PATCH 200).")


def compare_reopen(capture, reporter, nonowner, base, dsn, schema, break_case):
    title = "Reporter Reopen comparison"
    # This browser obtained its own valid proof while it owned the issue.
    # The fixture transfers ownership before submission to prove the route
    # rechecks current authority independently of a visible control.
    assignment.open_issue(nonowner, base, REOPEN_ISSUE, title)
    expect(nonowner.locator("#issue-lifecycle-form")).to_be_visible()
    projects.psql(dsn, f"""
        UPDATE {schema}.issues SET reporter_id='{assignment.PEER}' WHERE id='{REOPEN_ISSUE}';
    """)
    before = comparison_state(dsn, schema, REOPEN_ISSUE)
    refusal = apply_action(nonowner, "Reopen issue", expected_status=403)
    expect(nonowner.locator("#issue-lifecycle-error")).to_have_text("This issue status could not be changed.")
    assert comparison_state(dsn, schema, REOPEN_ISSUE) == before
    assert nonowner.reload().status == 200
    expect(nonowner.locator("#issue-lifecycle-form")).to_have_count(0)

    assignment.open_issue(reporter, base, REOPEN_ISSUE, title)
    form = reporter.locator("#issue-lifecycle-form")
    expect(form).to_be_visible()
    ordinary_available = form.locator('option[data-action="change_status"]').count() != 0
    expect(form.locator('option[data-action="reopen"]')).to_have_count(1)
    response = apply_action(reporter, "Reopen issue")
    assert response.request.post_data_json["action"] == "reopen"
    assert "status" not in response.request.post_data_json
    activity = reporter.locator('#issue-inspector [data-history-type="issue_reopened"]')
    expect(activity).to_contain_text(assignment.USERNAMES[assignment.PEER])
    assert reporter.reload().status == 200
    expect(activity).to_contain_text(assignment.USERNAMES[assignment.PEER])
    current = comparison_state(dsn, schema, REOPEN_ISSUE)
    actual = {
        "ordinary_unavailable": not ordinary_available,
        "nonowner_status": refusal.status,
        "succeeded": response.status == 200,
        "visible": [
            reporter.locator("#issue-inspector dd[data-issue-status]").inner_text(),
            reporter.locator("#issue-inspector dd[data-issue-resolution]").inner_text(),
        ],
        "stored_status": current["row"]["legacy_status"],
        "stored_resolution": current["row"]["legacy_resolution"],
        "history": [observed_history(current, "issue_reopened")],
    }
    reference = capture["reporter_reopen"]
    expected = {
        # The Go Inspector hides the ordinary control refused by the legacy route.
        "ordinary_unavailable": reference["ordinary_status_form_http"] == 403,
        "nonowner_status": reference["other_reporter_reopen_http"],
        "succeeded": reference["submit_http"] == 302,
        "visible": reference["shown"],
        "stored_status": reference["status"],
        "stored_resolution": reference["resolution"],
        "history": capture["reporter_status_history"],
    }
    if break_case == "reopen":
        actual["stored_resolution"] = 20
    compare_capture("reporter Reopen", expected, actual)
    print("Reporter Reopen comparison passed (legacy POST 302, Go PATCH 200).")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", default="all", choices=("all", "feedback", "reopen"))
    parser.add_argument("--break-case", choices=("feedback", "reopen"))
    args = parser.parse_args()
    if args.break_case is not None and args.case not in ("all", args.break_case):
        parser.error("--break-case must select a case run by --case")
    capture = load_capture()
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-status-journey-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", assignment.prepare_assignment_server),
    ):
        assignment.seed(dsn, schema)
        projects.psql(dsn, f"""
            UPDATE {schema}.issues SET status='resolved',legacy_status=80,resolution='fixed',legacy_resolution=20
            WHERE id='{assignment.ISSUE}';
        """)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                url = base + "/workspace?" + urlencode({"issue": assignment.ISSUE, "project": projects.PUBLIC_PROJECT})
                manager = browser.new_context(ignore_https_errors=True).new_page()
                peer = browser.new_context(ignore_https_errors=True).new_page()
                journey.sign_in(manager, base, password, assignment.USERNAMES[assignment.MANAGER], assignment.USERNAMES[assignment.MANAGER])
                journey.sign_in(peer, base, password, assignment.USERNAMES[assignment.PEER], assignment.USERNAMES[assignment.PEER])
                peer.goto(url)
                expect(peer.locator("#issue-inspector").get_by_role("heading", name="Pinned assignment fixture")).to_be_visible()
                expect(peer.locator("#issue-lifecycle-form")).to_have_count(0)
                manager.goto(url)
                expect(manager.locator("#issue-lifecycle-form")).to_be_visible(timeout=5000)
                apply_action(manager, "Reopen issue")
                expect(manager.locator('[data-history-type="issue_reopened"]')).to_contain_text(assignment.USERNAMES[assignment.MANAGER])
                assert issue_state(dsn, schema) == ["feedback", 20, "reopened", 30, 2]
                apply_action(manager, "Change status to assigned")
                expect(manager.locator('[data-history-type="issue_status_changed"]')).to_contain_text(assignment.USERNAMES[assignment.MANAGER])
                assert issue_state(dsn, schema) == ["in-progress", 50, "reopened", 30, 3]
                seed_comparison(dsn, schema)
                if args.case in ("all", "feedback"):
                    compare_feedback(capture, manager, base, dsn, schema, args.break_case)
                if args.case in ("all", "reopen"):
                    nonowner = browser.new_context(ignore_https_errors=True).new_page()
                    username = assignment.USERNAMES[assignment.HANDLER]
                    journey.sign_in(nonowner, base, password, username, username)
                    compare_reopen(capture, peer, nonowner, base, dsn, schema, args.break_case)
            finally:
                browser.close()
    print("Inspector reopen and status change preserved the stored Reopened resolution.")


if __name__ == "__main__":
    main()
