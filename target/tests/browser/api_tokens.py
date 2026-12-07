"""Create an API token on the settings page in a real browser and see its value once."""

import os
from pathlib import Path
import re
import secrets
import tempfile

from playwright.sync_api import expect, sync_playwright

import projects


SETTINGS = "/workspace/account/api-tokens"
TOKEN_VALUE = re.compile(r"[A-Za-z0-9_-]{43}")


def sign_in(page, base, password):
    page.goto(base + "/workspace/sign-in")
    page.get_by_label("Username").fill("pilot")
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in").click()
    expect(page).to_have_url(base + "/workspace")


def create_on_settings(page, base, name):
    settings = page.goto(base + SETTINGS)
    assert settings.status == 200, f"settings page returned {settings.status}"
    page.get_by_label("Token name").fill(name)
    with page.expect_response(base + SETTINGS) as creation:
        page.get_by_role("button", name="Create API token").click()
    response = creation.value
    value = page.locator("#api-token-value").inner_text().strip()
    return response, value


def stored_digests(dsn, schema):
    return projects.psql(dsn, f"SELECT string_agg(encode(digest, 'hex'), ',' ORDER BY name) FROM {schema}.api_tokens;")


# UR-288-0 c:7b75171c TestCase 21c774f2-4977-4cb4-930b-a00a3094e544
def test_value_shown_once(page, base, password, dsn, schema):
    sign_in(page, base, password)
    response, value = create_on_settings(page, base, "Browser integration")
    # UR-288-0 c:7b75171c the response shows the value once with a notice that it will not be shown again.
    assert response.status == 200 and response.headers["cache-control"] == "no-store"
    assert TOKEN_VALUE.fullmatch(value), value
    expect(page.get_by_text("this token will only be displayed once", exact=False)).to_be_visible()
    # UR-288-0 c:7b75171c the next settings view lists the name without the value.
    page.get_by_role("link", name="Back to API tokens").click()
    expect(page).to_have_url(base + SETTINGS)
    rows = page.locator("#api-token-list-div tbody tr")
    expect(rows).to_have_count(1)
    expect(rows.first.locator("td").first).to_have_text("Browser integration")
    assert value not in page.content()
    page.reload()
    assert value not in page.content()

    # UR-288-0 c:7b75171c a blank name is accepted and gets the generated name.
    response, blank_value = create_on_settings(page, base, "")
    assert response.status == 200 and TOKEN_VALUE.fullmatch(blank_value) and blank_value != value
    page.goto(base + SETTINGS)
    expect(rows).to_have_count(2)
    expect(page.locator("#api-token-list-div")).to_contain_text("pilot created on ")
    assert blank_value not in page.content() and value not in page.content()
    assert stored_digests(dsn, schema).count(",") == 1


def main():
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-api-tokens-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    try:
                        page = browser.new_context(ignore_https_errors=True).new_page()
                        test_value_shown_once(page, base, password, dsn, schema)
                    finally:
                        browser.close()
    print("API token creation shows the value once and lists the name without it.")


if __name__ == "__main__":
    main()
