"""Check the application's normal HTTPS root from signed-out and signed-in Chrome."""

import os
from pathlib import Path
import secrets
import tempfile

from playwright.sync_api import expect, sync_playwright

import projects


def expect_root_redirect(page, base, destination):
    with page.expect_response(base + "/") as redirect:
        page.goto(base + "/")
    assert redirect.value.status == 303
    assert redirect.value.headers["location"] == destination
    assert "set-cookie" not in redirect.value.headers
    expect(page).to_have_url(base + destination)


def main():
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory() as directory:
        with projects.database_fixture(dsn) as (_, app_dsn):
            with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
                channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL") or None
                browser = runtime.chromium.launch(channel=channel)
                try:
                    context = browser.new_context(ignore_https_errors=True)
                    page = context.new_page()
                    # UR-275 criterion 2535f78c-fa8e-5ac0-ad45-6d766a2f67b1, TestCase 13bea992-fe6f-4da4-a49a-960c7531f383.
                    expect_root_redirect(page, base, "/workspace/sign-in")
                    expect(page.get_by_role("button", name="Sign in", exact=True)).to_be_visible()
                    page.get_by_label("Username").fill("pilot")
                    page.get_by_label("Password").fill(password)
                    page.get_by_role("button", name="Sign in", exact=True).click()
                    expect(page).to_have_url(base + "/workspace")
                    # UR-275 criterion 4a4253c3-3f44-5d58-bf02-d4c352a655c6, TestCase 5cac3003-87b9-409e-90c1-cbb77c120ae5.
                    expect_root_redirect(page, base, "/workspace")
                    expect(page.locator("#current-account")).to_have_text("Pilot Reporter")
                finally:
                    browser.close()


if __name__ == "__main__":
    main()
