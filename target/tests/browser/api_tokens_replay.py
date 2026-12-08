"""Replay the legacy personal API token capture against the deployed Go settings page.

The legacy capture is docs/showcase/legacy-integration-operations-capture/credentials/run-a.json
at MantisBT 3c2f93d64fee9783154415b1aee99f733818601e, copied byte for byte to
testdata/legacy_credentials.json (SHA-256 81c0454490b19447e386908af923646c5f05d050fedaf753140fa6a068956daa).

Compared fields (EC-7) and their normalizations:
- listing.*: owner-only rows, used-then-unused order, the Never used label and
  the absence of values. Dates are compared as "rendered in the configured
  format" (legacy Y-m-d H:i:s as configured by the capture, target
  YYYY-MM-DD HH:MM UTC), not as values.
- creation.browser and creation.one_time_notice: the settings-page create
  leaves the new project, operation and expiry inputs empty, which gives the
  legacy-equivalent default scope and no expiry.
- revocation.browser, browser_notice, browser_list_return, rest_current and
  same_owner_missing.
- revocation.revoked_browser_request.owner_authenticated and
  revoked_rest_request.owner_authenticated: legacy falls back to cookie
  authentication with HTTP 200, the target answers 401; only whether the
  owner is still authenticated is compared.
- ordinary_request.last_use_advanced.
Generated names, ids, token length (legacy 32, target 43) and dates are not
compared. Legacy reauthentication, form-token, bare-token, protected-owner and
explicit-self fields are outside this Epic's settings and native routes and
are not compared.
"""

import argparse
import copy
from datetime import datetime, timezone
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import secrets
import tempfile

from playwright.sync_api import sync_playwright

import projects
from api_tokens import SETTINGS, TOKEN_VALUE, sign_in


CAPTURE = Path(__file__).with_name("testdata") / "legacy_credentials.json"
CAPTURE_SHA256 = "81c0454490b19447e386908af923646c5f05d050fedaf753140fa6a068956daa"
BROWSER_TOKEN_NAME = "Synthetic browser credential"
UNRELATED_NAME = "Unrelated CI fixture credential"
NATIVE = "/api/v1/users/me/token"
COMPARED = (
    ("listing", "owner_metadata_only"),
    ("listing", "recent_use_then_earliest_creation"),
    ("listing", "configured_dates"),
    ("listing", "unused_label"),
    ("listing", "secret_values_absent"),
    ("creation", "browser"),
    ("creation", "one_time_notice"),
    ("revocation", "browser"),
    ("revocation", "browser_notice"),
    ("revocation", "browser_list_return"),
    ("revocation", "rest_current"),
    ("revocation", "same_owner_missing"),
    ("revocation", "revoked_browser_request", "owner_authenticated"),
    ("revocation", "revoked_rest_request", "owner_authenticated"),
    ("ordinary_request", "last_use_advanced"),
)


class CaptureMismatch(AssertionError):
    def __init__(self, observation, actual, expected):
        self.observation = observation
        super().__init__(f"{observation}: observed {actual!r}, expected {expected!r}")


def load_capture():
    raw = CAPTURE.read_bytes()
    assert sha256(raw).hexdigest() == CAPTURE_SHA256, "legacy capture changed"
    return json.loads(raw)


def field(document, path):
    for key in path:
        document = document[key]
    return document


def set_field(document, path, value):
    for key in path[:-1]:
        document = document[key]
    document[path[-1]] = value


def compare(observed, expected):
    for path in COMPARED:
        actual, wanted = field(observed, path), field(expected, path)
        if actual != wanted:
            raise CaptureMismatch(".".join(path), actual, wanted)


def seed_unrelated(dsn, schema):
    digest = sha256(secrets.token_urlsafe(32).encode()).hexdigest()
    projects.psql(dsn, f"""
        INSERT INTO {schema}.api_tokens (id, owner_id, name, digest, project_ids, operations, created_at)
        VALUES (gen_random_uuid(), 'fixture-unrelated', '{UNRELATED_NAME}', decode('{digest}', 'hex'),
                ARRAY['{projects.PUBLIC_PROJECT}']::uuid[], ARRAY['issue-read'], now());""")


def owned_rows(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT COALESCE(json_agg(json_build_object('id', id, 'name', name, 'digest', encode(digest, 'hex'),
            'created', created_at, 'used', last_used_at)
            ORDER BY last_used_at DESC NULLS LAST, created_at, id), '[]')
        FROM {schema}.api_tokens WHERE owner_id = 'fixture-pilot';"""))


def minute(value):
    parsed = datetime.fromisoformat(value).astimezone(timezone.utc)
    return parsed.strftime("%Y-%m-%d %H:%M")


# UR-289-0 c:3fc52b9b, UR-290-0 c:2fc6e228, SR-349-0 c:416c1ae4 c:baf6430b
# Compared replay TestCase 19a49292-93d9-4e12-9d2d-7ea5af040292
def observe(page, request, base, password, dsn, schema):
    def native(method, path, value, data=None):
        return request.fetch(base + path, method=method, data=data, max_redirects=0,
                             headers={"Authorization": f"Bearer {value}"})

    def probe(value):
        # An authenticated owner reaches the route: an unknown token id is 404, not 401.
        return native("DELETE", NATIVE + "/d0000000-0000-4000-8000-00000000000d", value).status

    def owner_authenticated(value):
        return probe(value) == 404

    sign_in(page, base, password)
    settings = page.goto(base + SETTINGS)
    assert settings.status == 200, f"settings page returned {settings.status}"
    page.get_by_label("Token name").fill(BROWSER_TOKEN_NAME)
    with page.expect_response(base + SETTINGS) as creation:
        page.get_by_role("button", name="Create API token").click()
    disclosed = creation.value
    disclosure = page.content()
    browser_secret = page.locator("#api-token-value").inner_text().strip()
    assert TOKEN_VALUE.fullmatch(browser_secret)
    one_time_notice = ("Token to use for accessing API." in disclosure
                       and "this token will only be displayed once" in disclosure)
    rows = owned_rows(dsn, schema)
    assert len(rows) == 1 and rows[0]["digest"] == sha256(browser_secret.encode()).hexdigest()
    browser_id = rows[0]["id"]

    # Last use advances on an authenticated native request.
    before_use = rows[0]["used"]
    first_response = native("POST", NATIVE, browser_secret, {"name": ""})
    assert first_response.status == 201, first_response.text()
    first = first_response.json()
    last_use_advanced = before_use is None and owned_rows(dsn, schema)[0]["id"] == browser_id \
        and owned_rows(dsn, schema)[0]["used"] is not None
    second_response = native("POST", NATIVE, browser_secret, {"name": "   "})
    explicit_response = native("POST", NATIVE, browser_secret, {"name": " " + "X" * 128 + " "})
    assert second_response.status == 201 and explicit_response.status == 201
    second, explicit = second_response.json(), explicit_response.json()
    assert owner_authenticated(first["token"])

    page.goto(base + SETTINGS)
    contents = page.content()
    shown = [[cell.inner_text().strip() for cell in row.locator("td").all()[:3]]
             for row in page.locator("#api-token-list-div tbody tr").all()]
    expected = owned_rows(dsn, schema)
    secrets_shown = [browser_secret, first["token"], second["token"], explicit["token"]]
    listing = {
        "owner_metadata_only": [row[0] for row in shown] == [row["name"] for row in expected]
                               and UNRELATED_NAME not in contents,
        "recent_use_then_earliest_creation": [row["id"] for row in expected]
                                             == [first["id"], browser_id, second["id"], explicit["id"]],
        "configured_dates": [row[1:] for row in shown]
                            == [[minute(row["created"]), minute(row["used"]) if row["used"] else "Never used"]
                                for row in expected],
        "unused_label": next(row[2] for row in shown if row[0] == second["name"]),
        "secret_values_absent": not any(value in contents for value in secrets_shown)
                                and not any(row["digest"] in contents for row in expected),
    }

    revoke_row = page.locator("#api-token-list-div tbody tr").filter(has_text=BROWSER_TOKEN_NAME)
    with page.expect_response(base + SETTINGS + "/revoke") as revocation:
        revoke_row.get_by_role("button", name="Revoke").click()
    revoked = revocation.value
    revoked_text = page.content()
    browser_notice = f'API token "{BROWSER_TOKEN_NAME}" revoked.' in page.locator("main").inner_text()
    browser_list_return = page.get_by_role("link", name="Back to API tokens").get_attribute("href") == SETTINGS
    page.goto(base + SETTINGS)
    assert BROWSER_TOKEN_NAME not in page.content() and len(owned_rows(dsn, schema)) == 3
    # UR-290-0 c:2fc6e228: the next native request presenting the value revoked
    # from settings receives 401. Legacy answers 200 through its cookie fallback,
    # so the capture comparison below keeps only owner_authenticated; this
    # assertion checks the target status directly.
    revoked_status = probe(browser_secret)
    assert revoked_status == 401, f"revoked settings token returned {revoked_status}, expected 401"
    dead_browser = revoked_status == 404
    rest_current = native("DELETE", f"{NATIVE}/{second['id']}", first["token"]).status
    dead_rest = owner_authenticated(second["token"])
    missing = native("DELETE", f"{NATIVE}/{second['id']}", first["token"]).status
    assert owner_authenticated(first["token"]) and browser_secret not in revoked_text

    return {
        "listing": listing,
        "creation": {"browser": disclosed.status, "one_time_notice": one_time_notice},
        "revocation": {
            "browser": revoked.status, "browser_notice": browser_notice,
            "browser_list_return": browser_list_return, "rest_current": rest_current,
            "same_owner_missing": missing,
            "revoked_browser_request": {"owner_authenticated": dead_browser},
            "revoked_rest_request": {"owner_authenticated": dead_rest},
        },
        "ordinary_request": {"last_use_advanced": last_use_advanced},
    }


def run(altered=None):
    expected = load_capture()
    if altered is not None:
        expected = copy.deepcopy(expected)
        path, value = altered
        set_field(expected, path, value)
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-api-token-replay-") as directory:
        with projects.database_fixture(dsn) as (schema, app_dsn):
            seed_unrelated(dsn, schema)
            with projects.running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
                    request = runtime.request.new_context(ignore_https_errors=True)
                    try:
                        page = browser.new_context(ignore_https_errors=True, timezone_id="UTC").new_page()
                        observed = observe(page, request, base, password, dsn, schema)
                    finally:
                        request.dispose()
                        browser.close()
    compare(observed, expected)
    return observed


def main():
    argparse.ArgumentParser(description=__doc__).parse_args()
    run()
    print("API token settings matched the legacy credentials capture on every compared field.")


if __name__ == "__main__":
    main()
