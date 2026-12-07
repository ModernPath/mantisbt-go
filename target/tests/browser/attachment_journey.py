"""Exercise attachment workflows through the HTTPS workspace Inspector."""

import argparse
import os
from pathlib import Path
import secrets
import sys
import tempfile
from unittest.mock import patch
from urllib.parse import urlencode

from playwright.sync_api import expect, sync_playwright

import note_journey
import projects

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "parity"))
import attachment_download as fixtures


def open_inspector(page, issue_url):
    page.goto(issue_url)
    inspector = page.locator("#issue-inspector")
    expect(inspector.get_by_role("heading", name="Note journey issue", exact=True)).to_be_visible()
    return inspector


def download_attachment(page, inspector, base, file_id, filename, payload):
    route = f"/workspace/api/issues/{note_journey.ISSUE}/attachments/{file_id}/content"
    row = inspector.locator(f'[data-attachment-id="{file_id}"]')
    link = row.get_by_role("link", name=filename, exact=True)
    expect(link).to_be_visible()
    expect(link).to_have_attribute("href", route)
    assert f"{len(payload)} bytes" in row.inner_text(), f"Inspector size differs for {filename}"
    with page.expect_download() as downloaded:
        link.click()
    download = downloaded.value
    assert download.url == base + route, download.url
    assert download.suggested_filename == filename, download.suggested_filename
    assert download.path().read_bytes() == payload, f"Downloaded bytes differ for {filename}"


def expect_private_attachment_hidden(inspector):
    for file_id, filename, payload in (
        (fixtures.NOTE_FILE, fixtures.NOTE_NAME, fixtures.NOTE_BYTES),
        (fixtures.IMAGE_FILE, fixtures.IMAGE_NAME, fixtures.IMAGE_BYTES),
    ):
        expect(inspector.locator(f'[data-attachment-id="{file_id}"]')).to_have_count(0)
        expect(inspector.locator(f'a[href*="{file_id}"]')).to_have_count(0)
        assert filename not in inspector.inner_text(), f"Private filename {filename} was visible"
        assert f"{len(payload)} bytes" not in inspector.inner_text(), f"Size for {filename} was visible"


# UR-280 criterion 55764daf-5272-5f6d-b5d4-1d06bde4f4b1,
# TestCase b1a55add-73f7-4e62-a84e-404498ab063f.
def test_attachment_inspector_download(author, peer, base, password, dsn, schema):
    issue_url = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": note_journey.ISSUE})
    note_journey.sign_in(author, base, password, note_journey.AUTHOR_USERNAME, "Pilot Reporter")
    note_journey.sign_in(peer, base, password, "note-peer", "Note Peer")

    author_inspector = open_inspector(author, issue_url)
    download_attachment(author, author_inspector, base, fixtures.NOTE_FILE, fixtures.NOTE_NAME, fixtures.NOTE_BYTES)

    peer_inspector = open_inspector(peer, issue_url)
    download_attachment(peer, peer_inspector, base, fixtures.PUBLIC_FILE, fixtures.ISSUE_NAME, fixtures.ISSUE_BYTES)
    expect_private_attachment_hidden(peer_inspector)

    projects.psql(dsn, f"UPDATE {schema}.issue_notes SET visibility = 'public' WHERE id = '{fixtures.NOTE}';")
    peer_inspector = open_inspector(peer, issue_url)
    download_attachment(peer, peer_inspector, base, fixtures.NOTE_FILE, fixtures.NOTE_NAME, fixtures.NOTE_BYTES)

    projects.psql(dsn, f"UPDATE {schema}.issue_notes SET visibility = 'private' WHERE id = '{fixtures.NOTE}';")
    expect_private_attachment_hidden(open_inspector(peer, issue_url))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("journey", choices=("inspector-download",))
    parser.parse_args()
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-attachment-journey-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", fixtures.prepare_identities),
    ):
        fixtures.seed(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                with (
                    browser.new_context(ignore_https_errors=True, accept_downloads=True) as author,
                    browser.new_context(ignore_https_errors=True, accept_downloads=True) as peer,
                ):
                    test_attachment_inspector_download(author.new_page(), peer.new_page(), base, password, dsn, schema)
            finally:
                browser.close()
    print("Inspector attachment downloads, exact bytes and note visibility passed.")


if __name__ == "__main__":
    main()
