"""Replay a pinned MantisBT report through the deployed browser and storage boundaries."""

import argparse
import json
import os
from pathlib import Path
import re
import secrets
import tempfile
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright

from projects import CATEGORY, PUBLIC_PROJECT, database_fixture, fixture_connection, psql, running_server


FIXTURES = Path(__file__).with_name("testdata")
REPORT_FIXTURE = FIXTURES / "legacy_report.json"
READBACK_FIXTURE = FIXTURES / "legacy_issue_readback.json"
ACTOR_IDS = {"demo_reporter": "fixture-pilot"}
USERNAMES = {"demo_reporter": "pilot"}
STATUSES = {10: "new"}
RESOLUTIONS = {10: "open"}
VISIBILITIES = {10: "public"}
EVENTS = {1: "issue_created"}
RENDERED_EVENTS = {"New Issue": "issue_created"}
UUID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}")


def seed_capture_labels(dsn, schema, project, category):
    # Quote literal data for the disposable fixture, including embedded apostrophes.
    project = project.replace("'", "''")
    category = category.replace("'", "''")
    psql(
        dsn,
        f"""UPDATE {schema}.projects SET name = '{project}' WHERE id = '{PUBLIC_PROJECT}';
            UPDATE {schema}.project_categories SET name = '{category}' WHERE id = '{CATEGORY}';""",
    )


def row_counts(dsn, schema):
    return json.loads(
        psql(
            dsn,
            f"""SELECT json_build_array((SELECT count(*) FROM {schema}.issues),
                (SELECT count(*) FROM {schema}.issue_history),
                (SELECT count(*) FROM {schema}.issue_submission_receipts));""",
        )
    )


def persisted_issue(dsn, schema, issue_id):
    return json.loads(
        psql(
            dsn,
            f"""SELECT json_build_object(
                    'id', i.id, 'project_id', i.project_id, 'project', p.name,
                    'category_id', i.category_id, 'category', c.name, 'reporter', i.reporter_id,
                    'summary', i.summary, 'description', i.description, 'steps_to_reproduce', i.steps,
                    'additional_information', i.additional_information, 'status', i.status,
                    'resolution', i.resolution, 'visibility', i.visibility, 'assignee', i.assignee_id,
                    'history', (SELECT json_agg(json_build_object('type', h.event_type, 'actor', h.actor_id)
                                             ORDER BY h.id)
                                FROM {schema}.issue_history h WHERE h.issue_id = i.id),
                    'receipt_issue', r.issue_id, 'receipt_actor', r.actor_id, 'receipt_project', r.project_id
                )
                FROM {schema}.issues i
                JOIN {schema}.projects p ON p.id = i.project_id
                JOIN {schema}.project_categories c ON c.id = i.category_id
                JOIN {schema}.issue_submission_receipts r ON r.issue_id = i.id
                WHERE i.id = '{issue_id}';""",
        )
    )


def expected_projections(capture, issue_id):
    stored = capture["capture"]["stored"]
    event = capture["creation_history"]
    assert event["reporter_attributed"]
    detail = {
        "id": issue_id,
        "project": {"id": PUBLIC_PROJECT, "name": stored["project"]},
        "category": stored["category"],
        "reporter": USERNAMES[stored["reporter"]],
        "summary": stored["summary"],
        "description": stored["description"],
        "steps_to_reproduce": stored["steps_to_reproduce"],
        "additional_information": stored["additional_info"],
        "status": STATUSES[stored["status"]],
        "resolution": RESOLUTIONS[stored["resolution"]],
        "visibility": VISIBILITIES[stored["view_state"]],
        "history": [{"type": EVENTS[event["type"]], "actor": USERNAMES[event["actor"]]}],
    }
    durable = {
        **detail,
        "project": stored["project"],
        "project_id": PUBLIC_PROJECT,
        "category_id": CATEGORY,
        "reporter": ACTOR_IDS[stored["reporter"]],
        "history": [{"type": EVENTS[event["type"]], "actor": ACTOR_IDS[event["actor"]]}],
        "assignee": None,
        "receipt_issue": issue_id,
        "receipt_actor": ACTOR_IDS[stored["reporter"]],
        "receipt_project": PUBLIC_PROJECT,
    }
    return detail, durable


def projection_differences(actual, expected):
    return {field for field in actual.keys() | expected.keys()
            if field not in actual or field not in expected or actual[field] != expected[field]}


def submit_report(page, base, password, dsn, schema, reference):
    capture = reference["capture"]
    inputs = capture["inputs"]
    counts = capture["issue_count"]
    assert row_counts(dsn, schema) == [counts["before"], 0, 0]

    page.goto(base + "/workspace/sign-in")
    page.get_by_label("Username").fill(USERNAMES[capture["stored"]["reporter"]])
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in").click()
    expect(page).to_have_url(base + "/workspace")

    page.goto(base + "/workspace?project=" + PUBLIC_PROJECT)
    page.get_by_role("link", name="Report issue").click()
    category = page.get_by_label("Category")
    eligible = category.locator("option").evaluate_all(
        "(options) => options.filter((option) => option.value).map((option) => [option.value, option.text])"
    )
    assert eligible == [[CATEGORY, inputs["category"]]]
    category.select_option(CATEGORY)
    for label, field in (
        ("Summary", "summary"), ("Description", "description"),
        ("Steps to reproduce", "steps_to_reproduce"), ("Additional information", "additional_info"),
    ):
        page.get_by_label(label).fill(inputs[field])

    with page.expect_response(base + "/workspace/issues") as submission:
        page.get_by_role("button", name="Submit issue").click()
    response = submission.value
    assert response.status == 303
    location = response.header_value("location")
    destination = urlsplit(location)
    params = parse_qs(destination.query, keep_blank_values=True)
    issue_id, = params["issue"]
    assert UUID.fullmatch(issue_id)
    assert destination.path == "/workspace"
    assert not (destination.scheme or destination.netloc or destination.fragment)
    assert params == {"project": [PUBLIC_PROJECT], "issue": [issue_id]}
    expect(page).to_have_url(base + location)
    return issue_id


def observe_report(page, base, dsn, schema, reference, issue_id):
    capture = reference["capture"]
    inputs = capture["inputs"]
    counts = capture["issue_count"]
    row = page.locator(f'#issue-queue tr[data-issue-id="{issue_id}"]')
    expect(row.get_by_role("link", name=inputs["summary"])).to_be_visible()
    inspector = page.locator("#issue-inspector")
    for field in ("summary", "description", "steps_to_reproduce", "additional_info"):
        expect(inspector.get_by_text(inputs[field], exact=True)).to_be_visible()

    expected_detail, _ = expected_projections(reference, issue_id)
    for field in ("status", "resolution", "category", "reporter"):
        expect(inspector.locator(f"[data-issue-{field}]")).to_have_text(expected_detail[field])
    response = page.request.get(base + "/workspace/api/issues/" + issue_id)
    assert response.status == 200 and response.headers["cache-control"] == "no-store"
    actual_detail = response.json()
    actual_durable = persisted_issue(dsn, schema, issue_id)
    assert row_counts(dsn, schema) == [counts["after"], capture["stored"]["history_rows"], 1]

    return inspector, actual_detail, actual_durable


def assert_rendered_history(inspector, visibility, event_type, actor):
    expect(inspector.locator("[data-issue-visibility]")).to_have_text(visibility)
    history = inspector.locator("[data-issue-history] li")
    expect(history).to_have_count(1)
    expect(history).to_have_attribute("data-history-type", event_type)
    expect(history).to_have_text(f"{event_type} · {actor}")


def compare_projections(actual_detail, expected_detail, actual_durable, expected_durable, changed=None):
    expected_mismatches = {changed} if changed else set()
    detail_mismatches = projection_differences(actual_detail, expected_detail)
    durable_mismatches = projection_differences(actual_durable, expected_durable)
    assert detail_mismatches == expected_mismatches, f"API projection mismatches: {detail_mismatches}"
    assert durable_mismatches == expected_mismatches, f"PostgreSQL projection mismatches: {durable_mismatches}"


# UR-265/UR-270 report replay TestCase 42bf8b1b-ff01-47b2-acdd-e8f66fe64ed6.
# UR-265/UR-270 report break TestCase f9f4308a-e212-4ff2-9c98-d4d09a7f5b15.
def replay_report(page, base, password, dsn, schema, reference, changed):
    issue_id = submit_report(page, base, password, dsn, schema, reference)
    inspector, actual_detail, actual_durable = observe_report(page, base, dsn, schema, reference, issue_id)
    expected_detail, expected_durable = expected_projections(reference, issue_id)
    event, = expected_detail["history"]
    assert_rendered_history(inspector, expected_detail["visibility"], event["type"], event["actor"])
    if changed:
        changed_summary = expected_detail["summary"] + " [changed expectation]"
        expected_detail["summary"] = changed_summary
        expected_durable["summary"] = changed_summary
    compare_projections(actual_detail, expected_detail, actual_durable, expected_durable, changed)


# UR-270 readback replay TestCase eac7e750-d427-4729-839c-77ea22b6f8d4.
# UR-270 readback break TestCase 4263a12c-0f34-4251-8191-6f7af0a64493.
def replay_readback(page, base, password, dsn, schema, reference, changed):
    # The report capture supplies setup inputs. The independent UR-55 capture
    # supplies the assertions for visibility, event type and reporter attribution.
    readback = json.loads(READBACK_FIXTURE.read_text())
    rendered = readback["rendered"]
    stored_event = readback["stored_event"]
    assert stored_event["reporter_attributed"]
    issue_id = submit_report(page, base, password, dsn, schema, reference)
    inspector, actual_detail, actual_durable = observe_report(page, base, dsn, schema, reference, issue_id)
    assert_rendered_history(inspector, rendered["visibility"], RENDERED_EVENTS[rendered["event"]],
                            USERNAMES[rendered["actor"]])

    # Retain exact checks of the rest of the report projection and compare the
    # supplemental fields against their own capture rather than the setup data.
    expected_detail, expected_durable = expected_projections(reference, issue_id)
    expected_visibility = "private" if changed else VISIBILITIES[readback["stored_visibility"]]
    for expected, actors in ((expected_detail, USERNAMES), (expected_durable, ACTOR_IDS)):
        reporter = actors[stored_event["actor"]]
        expected.update(visibility=expected_visibility, reporter=reporter,
                        history=[{"type": EVENTS[stored_event["type"]], "actor": reporter}])
    compare_projections(actual_detail, expected_detail, actual_durable, expected_durable, changed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", choices=("report", "readback"), default="report")
    parser.add_argument("--break-expectation", choices=("summary", "visibility"))
    args = parser.parse_args()
    if args.break_expectation and args.break_expectation != {"report": "summary", "readback": "visibility"}[args.case]:
        parser.error("the selected break expectation does not apply to this case")
    replay = {"report": replay_report, "readback": replay_readback}[args.case]
    reference = json.loads(REPORT_FIXTURE.read_text())
    inputs = reference["capture"]["inputs"]
    dsn = fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-report-replay-") as directory:
        with database_fixture(dsn) as (schema, app_dsn):
            seed_capture_labels(dsn, schema, inputs["project"], inputs["category"])
            with running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        page = browser.new_page(ignore_https_errors=True)
                        replay(page, base, password, dsn, schema, reference, args.break_expectation)
                    finally:
                        browser.close()
    if args.break_expectation:
        print(f"{args.case.capitalize()} replay comparator rejected the changed {args.break_expectation} in API and database output.")
    else:
        print(f"Pinned {args.case} replay matched the browser, API and independently read PostgreSQL results.")


if __name__ == "__main__":
    main()
