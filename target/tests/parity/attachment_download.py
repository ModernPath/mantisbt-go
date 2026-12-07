"""Replay the pinned legacy attachment download through the normal Go HTTPS API."""

import argparse
from base64 import b64decode
from copy import deepcopy
from email.message import Message
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import sys
import tempfile
from unittest.mock import patch

from playwright.sync_api import sync_playwright

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "browser"))
import note_journey
import projects


REFERENCE = "3c2f93d64fee9783154415b1aee99f733818601e"
CAPTURE_DIR = Path(__file__).with_name("testdata") / "attachments"
PRIVATE_VERDICT = "linked_attachment.private_download_http.peer"
MANAGER = "attachment-manager"
NOTE = "94600000-0000-4000-8000-000000000001"
PUBLIC_FILE = "94600000-0000-4000-8000-000000000002"
NOTE_FILE = "94600000-0000-4000-8000-000000000003"
OTHER_ISSUE = "94600000-0000-4000-8000-000000000004"
IMAGE_FILE = "94600000-0000-4000-8000-000000000005"
ISSUE_NAME = "synthetic-public-download.txt"
NOTE_NAME = "synthetic-note-attachment.txt"
IMAGE_NAME = "synthetic-private-preview.png"
# Exact synthetic bytes from capture_attachment_read.py and capture_note_lifecycle.py.
ISSUE_BYTES = b"Synthetic public attachment contents.\n"
NOTE_BYTES = b"Synthetic note attachment\nReference byte sequence.\n"
IMAGE_BYTES = b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9I9foAAAAASUVORK5CYII=")


class CaptureMismatch(AssertionError):
    def __init__(self, differences):
        self.differences = differences
        super().__init__(f"Legacy attachment download mismatch: {differences}")


def load_capture(capture_dir):
    manifest = json.loads((capture_dir / "manifest.json").read_bytes())
    if manifest["legacy_reference"] != REFERENCE:
        raise ValueError("Attachment manifest names a different legacy runtime revision.")
    entry = manifest["requirements"]["UR-169-0"]
    if (entry["capture_case"], entry["capture_result"]) != (
        "cca323fe-83ca-4a95-aaef-52ef28069bd1", "65a6afea-a862-4056-abec-afdcb076efa3"
    ):
        raise ValueError("Attachment manifest names an unapproved capture case or result.")
    captured = {}
    for filename in ("attachment-read.json", "linked-attachment.json"):
        payload = (capture_dir / filename).read_bytes()
        if sha256(payload).hexdigest() != entry["sha256"][filename]:
            raise ValueError(f"Observation differs from the agreed UR-169-0 capture: {filename}")
        observation = json.loads(payload)
        if observation["legacy_reference"] != REFERENCE:
            raise ValueError(f"Unexpected legacy capture revision: {filename}")
        captured[filename] = observation
    return captured


def compare_capture(capture, actual):
    read = capture["attachment-read.json"]
    linked = capture["linked-attachment.json"]["linked_attachment"]
    # Only the scoped private-peer comparison equates the two denial statuses.
    legacy_peer = linked["private_download_http"]["peer"]
    target_peer = actual[PRIVATE_VERDICT]
    expected = {
        "browser.text_attachment_bytes_and_type_matched": read["browser"]["text_attachment_bytes_and_type_matched"],
        "rest.selected_file_metadata_and_base64_bytes": read["rest"]["selected_file_metadata_and_base64_bytes"],
        "rest.private_file_filtered_for_peer": read["rest"]["private_file_filtered_for_peer"],
        **{f"linked_attachment.{key}": linked[key] for key in (
            "authorized_downloads_matched_original_bytes", "filename", "bytes", "sha256", "public_peer_download_http",
        )},
        "linked_attachment.private_download_http.author": linked["private_download_http"]["author"],
        "linked_attachment.private_download_http.privileged": linked["private_download_http"]["privileged"],
        PRIVATE_VERDICT: "denied" if legacy_peer == 403 else legacy_peer,
    }
    normalized = {**actual, PRIVATE_VERDICT: "denied" if target_peer == 404 else target_peer}
    differences = {
        field: {"expected": value, "actual": normalized[field]}
        for field, value in expected.items()
        if value != normalized[field]
    }
    if differences:
        raise CaptureMismatch(differences)


def prepare_identities(directory, password):
    binary, accounts, cert, key = note_journey.prepare_server_with_peer(directory, password)
    identities = json.loads(accounts.read_text())
    identities.append({
        **identities[0], "id": MANAGER, "username": MANAGER, "display_name": "Attachment Manager",
    })
    accounts.write_text(json.dumps(identities))
    return binary, accounts, cert, key


def seed(dsn, schema):
    note_journey.seed(dsn, schema)
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{MANAGER}', 70);
        INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps,
            additional_information, status, resolution, visibility)
        VALUES ('{OTHER_ISSUE}', '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{note_journey.AUTHOR}',
            'Independent attachment control', '', '', '', 'new', 'open', 'public');
        INSERT INTO issue_notes (id, issue_id, author_id, note, visibility, created_at)
        VALUES ('{NOTE}', '{note_journey.ISSUE}', '{note_journey.AUTHOR}', 'Synthetic private note', 'private', now());
        INSERT INTO issue_attachments (id, issue_id, note_id, uploader_id, filename, media_type, byte_count, bytes)
        VALUES ('{PUBLIC_FILE}', '{note_journey.ISSUE}', NULL, '{note_journey.AUTHOR}',
            '{ISSUE_NAME}', 'text/plain', {len(ISSUE_BYTES)}, decode('{ISSUE_BYTES.hex()}', 'hex')),
            ('{NOTE_FILE}', '{note_journey.ISSUE}', '{NOTE}', '{note_journey.AUTHOR}',
            '{NOTE_NAME}', 'text/plain', {len(NOTE_BYTES)}, decode('{NOTE_BYTES.hex()}', 'hex')),
            ('{IMAGE_FILE}', '{note_journey.ISSUE}', '{NOTE}', '{note_journey.AUTHOR}',
            '{IMAGE_NAME}', 'image/png', {len(IMAGE_BYTES)}, decode('{IMAGE_BYTES.hex()}', 'hex'));
    """)


def metadata(response):
    headers = Message()
    headers["Content-Disposition"] = response.headers.get("content-disposition", "")
    return {
        "filename": headers.get_filename(),
        "type": response.headers.get("content-type", "").split(";", 1)[0].strip(),
        "disposition": headers.get_content_disposition(),
        "bytes": response.body(),
    }


def matches_file(response, name, payload, media_type="text/plain"):
    return response.status == 200 and metadata(response) == {
        "filename": name, "type": media_type, "disposition": "attachment", "bytes": payload,
    }


def matches_listing(response, attachment_id, name, payload, media_type="text/plain"):
    assert response.status == 200, response.status
    return any(
        item["id"] == attachment_id and item["filename"] == name and item["media_type"] == media_type
        and item["byte_count"] == len(payload)
        for item in response.json().get("attachments", [])
    )


def assert_refused(response, status):
    assert response.status == status, response.status
    assert "content-disposition" not in response.headers
    assert NOTE_NAME.encode() not in response.body() and NOTE_BYTES not in response.body()
    assert IMAGE_NAME.encode() not in response.body() and IMAGE_BYTES not in response.body()


def observe_target(browser, base, password, dsn, schema):
    issue_url = f"{base}/workspace/api/issues/{note_journey.ISSUE}"
    issue_file = f"{issue_url}/attachments/{PUBLIC_FILE}/content"
    note_file = f"{issue_url}/attachments/{NOTE_FILE}/content"
    image_file = f"{issue_url}/attachments/{IMAGE_FILE}/content"
    with browser.new_context(ignore_https_errors=True) as author, browser.new_context(ignore_https_errors=True) as peer, \
            browser.new_context(ignore_https_errors=True) as manager, browser.new_context(ignore_https_errors=True) as guest:
        for context, username, display in (
            (author, note_journey.AUTHOR_USERNAME, "Pilot Reporter"),
            (peer, "note-peer", "Note Peer"),
            (manager, MANAGER, "Attachment Manager"),
        ):
            note_journey.sign_in(context.new_page(), base, password, username, display)
        public = peer.request.get(issue_file)
        assert public.status == 200, f"Authenticated issue attachment should download, got {public.status}"
        owner_file = author.request.get(note_file)
        owner_image = author.request.get(image_file)
        manager_file = manager.request.get(note_file)
        private_peer = peer.request.get(note_file)
        owner_detail = author.request.get(issue_url)
        peer_detail = peer.request.get(issue_url)
        peer_listing = peer_detail.json().get("attachments", [])
        assert matches_listing(peer_detail, PUBLIC_FILE, ISSUE_NAME, ISSUE_BYTES), "Public attachment missing from peer listing"
        assert matches_listing(owner_detail, NOTE_FILE, NOTE_NAME, NOTE_BYTES), "Private attachment missing from author listing"
        projects.psql(dsn, f"UPDATE {schema}.issue_notes SET visibility = 'public' WHERE id = '{NOTE}';")
        published = peer.request.get(note_file)
        assert matches_file(published, NOTE_NAME, NOTE_BYTES), "Published note attachment bytes differ"
        assert matches_file(author.request.get(note_file), NOTE_NAME, NOTE_BYTES)
        assert matches_file(manager.request.get(note_file), NOTE_NAME, NOTE_BYTES)
        projects.psql(dsn, f"UPDATE {schema}.issue_notes SET visibility = 'private' WHERE id = '{NOTE}';")
        assert_refused(peer.request.get(note_file), 404)
        assert matches_file(author.request.get(note_file), NOTE_NAME, NOTE_BYTES)
        assert matches_file(manager.request.get(note_file), NOTE_NAME, NOTE_BYTES)
        assert_refused(guest.request.get(issue_file), 401)
        wrong_issue = f"{base}/workspace/api/issues/{OTHER_ISSUE}/attachments/{NOTE_FILE}/content"
        assert_refused(author.request.get(wrong_issue), 404)
        assert_refused(private_peer, 404)
        assert_refused(peer.request.get(image_file), 404)
        delivered = metadata(owner_file)
        return {
            "browser.text_attachment_bytes_and_type_matched": matches_file(public, ISSUE_NAME, ISSUE_BYTES),
            "rest.selected_file_metadata_and_base64_bytes": all((
                matches_file(public, ISSUE_NAME, ISSUE_BYTES), matches_file(owner_image, IMAGE_NAME, IMAGE_BYTES, "image/png"),
                matches_listing(owner_detail, PUBLIC_FILE, ISSUE_NAME, ISSUE_BYTES),
                matches_listing(owner_detail, IMAGE_FILE, IMAGE_NAME, IMAGE_BYTES, "image/png"),
            )),
            "rest.private_file_filtered_for_peer": all(
                item["id"] not in (NOTE_FILE, IMAGE_FILE) and item["filename"] not in (NOTE_NAME, IMAGE_NAME)
                for item in peer_listing
            ),
            "linked_attachment.authorized_downloads_matched_original_bytes": all(
                matches_file(response, NOTE_NAME, NOTE_BYTES) for response in (owner_file, manager_file, published)
            ),
            "linked_attachment.filename": delivered["filename"],
            "linked_attachment.bytes": len(delivered["bytes"]),
            "linked_attachment.sha256": sha256(delivered["bytes"]).hexdigest(),
            "linked_attachment.private_download_http.author": owner_file.status,
            "linked_attachment.private_download_http.privileged": manager_file.status,
            "linked_attachment.public_peer_download_http": published.status,
            PRIVATE_VERDICT: private_peer.status,
        }


# UR-280 TestCase 912b6158-276f-45c6-9e0c-58d4452beb98.
def test_attachment_content_replay(capture, actual):
    compare_capture(capture, actual)


# UR-280 break TestCase d1925d78-accc-4bac-9550-4c365a4d53c5.
def test_attachment_content_visibility_break(capture, actual):
    altered = deepcopy(capture)
    altered["linked-attachment.json"]["linked_attachment"]["private_download_http"]["peer"] = 200
    try:
        test_attachment_content_replay(altered, actual)
    except CaptureMismatch as mismatch:
        assert mismatch.differences == {PRIVATE_VERDICT: {"expected": 200, "actual": "denied"}}, mismatch
        return
    raise AssertionError(f"Replay failed to identify altered field {PRIVATE_VERDICT}.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--break-expectation", choices=("private-note-visibility",))
    args = parser.parse_args()
    capture = load_capture(CAPTURE_DIR)
    dsn = os.environ["MANTIS_PILOT_PG_DSN"]
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-attachment-replay-") as temp, sync_playwright() as runtime, \
            projects.database_fixture(dsn) as (schema, app_dsn), patch.object(projects, "prepare_server", prepare_identities):
        seed(dsn, schema)
        with projects.running_server(Path(temp), password, app_dsn) as base:
            browser = runtime.chromium.launch()
            try:
                actual = observe_target(browser, base, password, dsn, schema)
            finally:
                browser.close()
    if args.break_expectation:
        test_attachment_content_visibility_break(capture, actual)
        print(f"Attachment download replay detected the changed legacy field {PRIVATE_VERDICT}.")
    else:
        test_attachment_content_replay(capture, actual)
        print("Attachment download replay matched the approved legacy observations and target access assertions.")


if __name__ == "__main__":
    main()
