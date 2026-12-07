"""Replay the captured twenty-row legacy queue against the deployed Go workspace."""

import argparse
import os
from pathlib import Path
import secrets
import tempfile

from playwright.sync_api import expect, sync_playwright

import projects
from workspace_queue import issue, row_ids, sign_in


ORDINARY = ("ordinary-ur", "ordinary-sr")


class CaptureMismatch(AssertionError):
    def __init__(self, observation, actual, expected):
        self.observation = observation
        super().__init__(f"{observation}: observed {actual}, expected {expected}")


def equal(observation, actual, expected):
    if actual != expected:
        raise CaptureMismatch(observation, actual, expected)


def seed_ordinary(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility, created_at, updated_at)
        SELECT ('94000000-0000-4000-8000-' || lpad(i::text,12,'0'))::uuid,
            '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', 'fixture-pilot',
            'Comparison issue ' || i, 'Stored description ' || i, '', '',
            CASE WHEN i<=808 THEN 'new' WHEN i<=816 THEN 'in-progress' ELSE 'resolved' END,
            'open', 'public', '2024-01-01'::timestamptz - i*INTERVAL '1 second',
            '2024-01-01'::timestamptz - i*INTERVAL '1 second'
        FROM generate_series(801,824) AS fixture(i);
        INSERT INTO issues
            (id, project_id, category_id, reporter_id, summary, description, steps,
             additional_information, status, resolution, visibility)
        VALUES ('{issue(704)}','{projects.PUBLIC_PROJECT}','{projects.CATEGORY}','another-actor',
                'Unreadable control','','','','new','open','private');
        """)


# UR-93-0 replay 8e5971c3-a76d-4754-a248-5d378cc297f8 verifies criterion 351c9d11-dae2-5418-949a-2bbba450a780.
# SR-127-0 replay 505e0203-9d36-4e06-ac21-a75d4915cbff verifies criterion 7e66160f-c12a-5da5-9b1e-cce445ab75d9.
def replay_ordinary(page, base, mode, altered):
    path = f"{base}/workspace?project={projects.PUBLIC_PROJECT}"
    first = list(range(801, 821))
    second = list(range(821, 825))
    if altered and mode == "ordinary-ur":
        second[-1] = 825
    if altered and mode == "ordinary-sr":
        first[-1] = 704

    response = page.goto(path)
    equal("ordinary HTTP status", response.status, 200)
    equal("ordinary selected project", page.locator("#current-project").inner_text(), "Public Intake")
    equal("ordinary first-page membership", row_ids(page), [issue(i) for i in first])
    equal("ordinary first-page range", page.locator("#queue-range").inner_text(), "1–20 of 24")
    equal("ordinary first-page previous count", page.get_by_role("link", name="Previous", exact=True).count(), 0)
    for status in ("new", "in-progress", "resolved"):
        equal(f"authorized {status} count", page.locator(f"#count-{status}").inner_text(), "8")
    page.get_by_role("link", name="Next", exact=True).click()
    expect(page).to_have_url(f"{base}/workspace?page=2&project={projects.PUBLIC_PROJECT}")
    equal("ordinary second-page membership", row_ids(page), [issue(i) for i in second])
    equal("ordinary second-page range", page.locator("#queue-range").inner_text(), "21–24 of 24")
    equal("ordinary last-page next count", page.get_by_role("link", name="Next", exact=True).count(), 0)
    page.get_by_role("link", name="Previous", exact=True).click()
    equal("ordinary restored first-page membership", row_ids(page), [issue(i) for i in first])


def run(mode, altered=False):
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-queue-replay-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            seed_ordinary(dsn, schema)
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        context = browser.new_context(ignore_https_errors=True)
                        page = context.new_page()
                        sign_in(page, base, password)
                        replay_ordinary(page, base, mode, altered)
                    finally:
                        browser.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=ORDINARY)
    case = parser.parse_args().case
    run(case)
    print(f"{case}: target matched the captured ordinary queue")


if __name__ == "__main__":
    main()
