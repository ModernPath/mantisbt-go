"""Exercise the normal Inspector reopen and status paths against PostgreSQL."""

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


def issue_state(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_array(status,legacy_status,resolution,legacy_resolution,write_revision)
        FROM {schema}.issues WHERE id='{assignment.ISSUE}';
    """))


def apply_action(page, label):
    form = page.locator("#issue-lifecycle-form")
    form.get_by_label("Available action").select_option(label=label)
    with page.expect_response(lambda response: response.request.method == "PATCH" and response.url.endswith("/status")) as changed:
        form.get_by_role("button", name="Apply status change").click()
    assert changed.value.status == 200, changed.value.text()


def main():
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
            finally:
                browser.close()
    print("Inspector reopen and status change preserved the stored Reopened resolution.")


if __name__ == "__main__":
    main()
