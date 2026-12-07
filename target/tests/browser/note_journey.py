"""Verify authorized public and private note creation over HTTPS."""

import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch
from urllib.parse import parse_qs, urlencode, urlsplit

from playwright.sync_api import expect, sync_playwright

import projects


ISSUE = "94500000-0000-4000-8000-000000000001"
AUTHOR = "fixture-pilot"
AUTHOR_USERNAME = "pilot"
PEER = "fixture-note-peer"
PUBLIC_NOTE = "Jasper conversation marker"
PRIVATE_NOTE = "Tourmaline conversation marker"


def prepare_server_with_peer(directory, password):
    binary, accounts, cert, key = original_prepare_server(directory, password)
    identities = json.loads(accounts.read_text())
    reporter, = identities
    identities.append({
        **reporter,
        "id": PEER,
        "username": "note-peer",
        "display_name": "Note Peer",
    })
    accounts.write_text(json.dumps(identities))
    return binary, accounts, cert, key


original_prepare_server = projects.prepare_server


def seed(dsn, schema):
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{AUTHOR}', 25),
               ('{projects.PUBLIC_PROJECT}', '{PEER}', 25);
        INSERT INTO issues (
            id, project_id, category_id, reporter_id, summary, description, steps,
            additional_information, status, resolution, visibility
        ) VALUES (
            '{ISSUE}', '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{AUTHOR}',
            'Note journey issue', 'Public issue for the two Reporters', '', '', 'new', 'open', 'public'
        );
    """)


def sign_in(page, base, password, username, display_name):
    page.goto(base + "/workspace")
    expect(page).to_have_url(base + "/workspace/sign-in")
    page.get_by_label("Username").fill(username)
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in", exact=True).click()
    expect(page).to_have_url(base + "/workspace")
    expect(page.locator("#current-account")).to_have_text(display_name)


def stored_notes(dsn, schema, note):
    records = projects.psql(dsn, f"""
        SELECT COALESCE(jsonb_agg(jsonb_build_array(id, author_id, visibility, note)), '[]'::jsonb)
        FROM {schema}.issue_notes
        WHERE issue_id = '{ISSUE}' AND note IN ('{PUBLIC_NOTE}', '{PRIVATE_NOTE}');
    """)
    return [record for record in json.loads(records) if record[-1] == note]


def post_note(page, base, body, visibility):
    inspector = page.locator("#issue-inspector")
    form = inspector.locator("#note-create-form")
    expect(form).to_be_visible()
    form.get_by_label("Note", exact=True).fill(f"  {body}  ")
    form.get_by_label("Visibility", exact=True).select_option(visibility)
    path = f"/workspace/api/issues/{ISSUE}/notes"
    with page.expect_response(lambda response: response.url == base + path and response.request.method == "POST") as submitted:
        form.get_by_role("button", name="Add note", exact=True).click()
    assert submitted.value.status == 303, submitted.value.status
    destination = urlsplit(submitted.value.headers["location"])
    assert destination.path == "/workspace"
    assert parse_qs(destination.query) == {"project": [projects.PUBLIC_PROJECT], "issue": [ISSUE]}
    expect(inspector.get_by_role("heading", name="Note journey issue", exact=True)).to_be_visible()


def expect_note(page, note_id, body):
    note = page.locator(f'#issue-inspector [data-imported-note-id="{note_id}"]')
    rendered = note.locator("[data-imported-note-body]")
    expect(rendered).to_be_visible()
    assert rendered.text_content() == body
    expect(note.locator("[data-note-author]")).to_have_text(AUTHOR_USERNAME)


def expect_creation_activity(page, *note_ids):
    events = page.locator('#issue-inspector [data-issue-history] [data-history-type="note_added"]')
    expect(events).to_have_count(len(note_ids))
    for note_id in note_ids:
        event = events.and_(page.locator(f'[data-note-id="{note_id}"]'))
        expect(event).to_be_visible()
        assert event.inner_text().rsplit("·", 1)[-1].strip() == AUTHOR_USERNAME


def search(page, base, scope, term, *, temporary, matches):
    page.goto(scope)
    if temporary:
        page.get_by_text("Temporary search", exact=True).click()
        form = page.get_by_role("form", name="Temporary search", exact=True)
        form.get_by_label("Search", exact=True).fill(term)
        with page.expect_response(lambda response: response.url.startswith(base + "/workspace/search?")) as submitted:
            form.get_by_role("button", name="Search temporarily", exact=True).click()
        assert submitted.value.status == 303
        query = parse_qs(urlsplit(page.url).query)
        assert query["view"] == ["temporary"] and query["project"] == [projects.PUBLIC_PROJECT]
    else:
        form = page.get_by_role("form", name="Filter issues", exact=True)
        form.get_by_label("Search", exact=True).fill(term)
        form.get_by_role("button", name="Apply filters", exact=True).click()
        assert parse_qs(urlsplit(page.url).query) == {"project": [projects.PUBLIC_PROJECT], "q": [term]}
    expect(page.locator("#issue-queue tbody tr")).to_have_count(int(matches))
    expect(page.locator(f'#issue-queue tbody tr[data-issue-id="{ISSUE}"]')).to_have_count(int(matches))


# U1 criterion 2178156f-bcfc-5a55-bd39-a41b92b63aa9,
# TestCase c690487d-2c41-4f1d-a1de-8712026d2cb7.
def test_note_creation_inspector(reporter, peer, base, password, dsn, schema):
    scope = f"{base}/workspace?project={projects.PUBLIC_PROJECT}"
    issue = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": ISSUE})
    sign_in(reporter, base, password, AUTHOR_USERNAME, "Pilot Reporter")
    sign_in(peer, base, password, "note-peer", "Note Peer")
    reporter.goto(issue)
    expect_creation_activity(reporter)

    note_ids = {}
    for visibility, body in (("public", PUBLIC_NOTE), ("private", PRIVATE_NOTE)):
        post_note(reporter, base, body, visibility)
        (note_id, actor, saved_visibility, saved_body), = stored_notes(dsn, schema, body)
        assert (actor, saved_visibility, saved_body) == (AUTHOR, visibility, body)
        expect_note(reporter, note_id, body)
        note_ids[visibility] = note_id
        expect_creation_activity(reporter, *note_ids.values())

    peer.goto(issue)
    expect(peer.locator("#issue-inspector h2")).to_have_text("Note journey issue")
    expect_note(peer, note_ids["public"], PUBLIC_NOTE)
    expect(peer.locator(f'[data-imported-note-id="{note_ids["private"]}"]')).to_have_count(0)
    assert PRIVATE_NOTE not in peer.content()
    expect_creation_activity(peer, note_ids["public"])
    expect(peer.locator(f'[data-note-id="{note_ids["private"]}"]')).to_have_count(0)

    search(peer, base, scope, PUBLIC_NOTE, temporary=True, matches=True)
    search(peer, base, scope, PRIVATE_NOTE, temporary=True, matches=False)
    search(reporter, base, scope, PRIVATE_NOTE, temporary=True, matches=True)
    for body in (PUBLIC_NOTE, PRIVATE_NOTE):
        search(peer, base, scope, body, temporary=False, matches=False)
        search(reporter, base, scope, body, temporary=False, matches=False)
    search(peer, base, scope, "Note journey issue", temporary=False, matches=True)


def main():
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-note-journey-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", prepare_server_with_peer),
    ):
        seed(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                reporter = browser.new_context(ignore_https_errors=True)
                peer = browser.new_context(ignore_https_errors=True)
                test_note_creation_inspector(reporter.new_page(), peer.new_page(), base, password, dsn, schema)
            finally:
                browser.close()
    print("Public and private note creation, persisted visibility and scoped activity and search passed.")


if __name__ == "__main__":
    main()
