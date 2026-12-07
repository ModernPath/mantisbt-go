"""Replay the pinned legacy upload behaviors through the normal Go HTTPS API."""

import argparse
from copy import deepcopy
from hashlib import sha256
import json
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch

from playwright.sync_api import sync_playwright

from attachment_download import (
    CAPTURE_DIR, MANAGER, REFERENCE, matches_file, matches_listing,
    note_journey, prepare_identities, projects,
)


ATOMIC_FIELD = "rest.one_invalid_file_refused_entire_batch"
NOTE = "94630000-0000-4000-8000-000000000003"
READ_ONLY_ISSUE = "94630000-0000-4000-8000-000000000004"
REST_NAME = "synthetic-rest-boundary.txt"
SOAP_NAME = "synthetic-soap-boundary.txt"
NOTE_NAME = "synthetic-note-upload.txt"


class CaptureMismatch(AssertionError):
    def __init__(self, differences):
        self.differences = differences
        super().__init__(f"Legacy attachment upload mismatch: {differences}")


def load_capture():
    manifest = json.loads((CAPTURE_DIR / "manifest.json").read_bytes())
    entry = manifest["requirements"]["UR-168-0"]
    if manifest["legacy_reference"] != REFERENCE or (entry["capture_case"], entry["capture_result"]) != (
        "b6656530-a08c-4204-b121-ce2593f5dab5", "8186024a-c646-48bb-b38f-dd8c12e2232f"
    ):
        raise ValueError("Attachment manifest names an unapproved upload capture.")
    filename = "attachment-write.json"
    payload = (CAPTURE_DIR / filename).read_bytes()
    if sha256(payload).hexdigest() != entry["sha256"][filename]:
        raise ValueError("Observation differs from the agreed UR-168-0 capture.")
    capture = json.loads(payload)
    if capture["legacy_reference"] != REFERENCE:
        raise ValueError("Unexpected legacy upload capture revision.")
    return capture


def seed(dsn, schema, byte_limit):
    note_journey.seed(dsn, schema)
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE project_members SET role_level = 55
        WHERE project_id = '{projects.PUBLIC_PROJECT}' AND actor_id = '{note_journey.AUTHOR}';
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{MANAGER}', 70);
        INSERT INTO issues (id, project_id, category_id, reporter_id, summary, description, steps,
            additional_information, status, resolution, visibility)
        VALUES ('{READ_ONLY_ISSUE}', '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{note_journey.AUTHOR}',
            'Read-only upload control', '', '', '', 'new', 'open', 'public');
        INSERT INTO issue_notes (id, issue_id, author_id, note, visibility)
        VALUES ('{NOTE}', '{note_journey.ISSUE}', '{note_journey.AUTHOR}', 'Visible to its owner', 'private');
        INSERT INTO issue_attachment_upload_policies (project_id, max_file_bytes, max_files, allowed_extensions, media_types)
        VALUES ('{projects.PUBLIC_PROJECT}', {int(byte_limit)}, 2, ARRAY['txt'], jsonb_build_object('txt', 'text/plain'));
    """)


def upload_proof(page, url, byte_limit, *, note_id=None):
    response = page.request.get(url, params={"note_id": note_id} if note_id else None)
    assert response.status == 200, f"Authorized upload proof returned {response.status}, expected 200."
    proof = response.json()
    assert proof.get("note_id") == note_id and proof["form_token"] and proof["submission_key"], proof
    assert proof["limits"]["file_bytes"] == byte_limit, proof
    return proof


def submit_upload(page, url, proof, files):
    with page.expect_response(lambda response: response.url == url and response.request.method == "POST") as submitted:
        page.evaluate(
            """async ({url, proof, files}) => {
                const form = new FormData();
                form.set('form_token', proof.form_token);
                form.set('submission_key', proof.submission_key);
                if (proof.note_id) form.set('note_id', proof.note_id);
                for (const [name, bytes] of files) {
                    form.append('files', new File([new Uint8Array(bytes)], name, {type: 'text/plain'}));
                }
                await (await fetch(url, {method: 'POST', body: form})).arrayBuffer();
            }""",
            {"url": url, "proof": proof, "files": [(filename, list(content)) for filename, content in files]},
        )
    return submitted.value


def stored_attachments(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT COALESCE(jsonb_agg(jsonb_build_object(
            'id', id, 'issue_id', issue_id, 'note_id', note_id, 'uploader_id', uploader_id,
            'filename', filename, 'media_type', media_type, 'byte_count', byte_count,
            'bytes', encode(bytes, 'hex')
        ) ORDER BY id), '[]'::jsonb) FROM {schema}.issue_attachments;
    """))


def attachment_write_counts(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_array(
            (SELECT count(*) FROM {schema}.issue_attachment_activity),
            (SELECT count(*) FROM {schema}.issue_attachment_upload_receipts)
        );
    """))


def assert_accepted_upload(page, issue_url, response, filename, content):
    assert response.status == 201, f"Accepted multipart upload returned {response.status}, expected 201."
    file, = response.json()["files"]
    assert file == {"id": file["id"], "filename": filename, "media_type": "text/plain", "byte_count": len(content)}, file
    attachment = f"{issue_url}/attachments/{file['id']}/content"
    assert matches_file(page.request.get(attachment), filename, content), filename
    assert matches_listing(page.request.get(issue_url), file["id"], filename, content), filename
    return file["id"]


def observe_target(browser, base, password, dsn, schema, byte_limit):
    issue = f"{base}/workspace/api/issues/{note_journey.ISSUE}"
    uploads = issue + "/attachments"
    readonly = f"{base}/workspace/api/issues/{READ_ONLY_ISSUE}/attachments"
    exact_bytes = b"A" * byte_limit
    note_bytes = b"Synthetic existing note upload.\n"
    with browser.new_context(ignore_https_errors=True) as manager, browser.new_context(ignore_https_errors=True) as owner, \
            browser.new_context(ignore_https_errors=True) as peer:
        manager_page, owner_page, peer_page = manager.new_page(), owner.new_page(), peer.new_page()
        note_journey.sign_in(manager_page, base, password, MANAGER, "Attachment Manager")
        note_journey.sign_in(owner_page, base, password, note_journey.AUTHOR_USERNAME, "Pilot Reporter")
        note_journey.sign_in(peer_page, base, password, "note-peer", "Note Peer")

        rejected = submit_upload(manager_page, uploads, upload_proof(manager_page, uploads, byte_limit), (
            (REST_NAME, exact_bytes), ("disallowed.bin", b"B"),
        ))
        rejected_batch = (
            rejected.status == 422 and "files" not in rejected.json()
            and stored_attachments(dsn, schema) == [] and attachment_write_counts(dsn, schema) == [0, 0]
            and manager_page.request.get(issue).json().get("attachments", []) == []
        )
        assert rejected_batch, "A rejected upload batch left bytes, an activity, or a successful receipt."

        proof = upload_proof(owner_page, readonly, byte_limit)
        projects.psql(dsn, f"UPDATE {schema}.issues SET status = 'resolved' WHERE id = '{READ_ONLY_ISSUE}';")
        denied = submit_upload(owner_page, readonly, proof, ((REST_NAME, exact_bytes),))
        assert denied.status == 403 and "files" not in denied.json(), denied.status
        assert stored_attachments(dsn, schema) == [] and attachment_write_counts(dsn, schema) == [0, 0]

        rest_response = submit_upload(manager_page, uploads, upload_proof(manager_page, uploads, byte_limit), (
            (REST_NAME, exact_bytes),
        ))
        rest_id = assert_accepted_upload(manager_page, issue, rest_response, REST_NAME, exact_bytes)
        second_response = submit_upload(owner_page, uploads, upload_proof(owner_page, uploads, byte_limit), (
            (SOAP_NAME, exact_bytes),
        ))
        second_id = assert_accepted_upload(owner_page, issue, second_response, SOAP_NAME, exact_bytes)
        note_response = submit_upload(owner_page, uploads, upload_proof(owner_page, uploads, byte_limit, note_id=NOTE), (
            (NOTE_NAME, note_bytes),
        ))
        note_file_id = assert_accepted_upload(owner_page, issue, note_response, NOTE_NAME, note_bytes)
        assert peer_page.request.get(f"{issue}/attachments/{note_file_id}/content").status == 404
        assert not matches_listing(peer_page.request.get(issue), note_file_id, NOTE_NAME, note_bytes)

    rows = {row["id"]: row for row in stored_attachments(dsn, schema)}
    assert set(rows) == {rest_id, second_id, note_file_id} and attachment_write_counts(dsn, schema) == [3, 3]
    for file_id, actor, parent, filename, content in (
        (rest_id, MANAGER, None, REST_NAME, exact_bytes),
        (second_id, note_journey.AUTHOR, None, SOAP_NAME, exact_bytes),
        (note_file_id, note_journey.AUTHOR, NOTE, NOTE_NAME, note_bytes),
    ):
        assert rows[file_id] == {
            "id": file_id, "issue_id": note_journey.ISSUE, "note_id": parent, "uploader_id": actor,
            "filename": filename, "media_type": "text/plain", "byte_count": len(content), "bytes": content.hex(),
        }, rows[file_id]
    # Normalize only the identity and outcome fields the legacy capture retained.
    return {
        "rest.exact_decoded_bytes_and_metadata": bytes.fromhex(rows[rest_id]["bytes"]) == exact_bytes,
        ATOMIC_FIELD: rejected_batch,
        "rest.read_only_issue_http": denied.status,
        "rest.stored_uploader": "authenticated caller" if rows[rest_id]["uploader_id"] == MANAGER else rows[rest_id]["uploader_id"],
        "soap.exact_limit_bytes_stored": rows[second_id]["byte_count"] == byte_limit,
    }


# UR-281 TestCase 3fc1ea84-d7bb-48a9-a936-b29cc84ed70f.
def test_attachment_upload_replay(capture, actual):
    expected = {
        "rest.exact_decoded_bytes_and_metadata": capture["rest"]["exact_decoded_bytes_and_metadata"],
        ATOMIC_FIELD: capture["rest"]["one_invalid_file_refused_entire_batch"],
        "rest.read_only_issue_http": capture["rest"]["read_only_issue_http"],
        "rest.stored_uploader": capture["rest"]["stored_uploader"],
        "soap.exact_limit_bytes_stored": capture["soap"]["exact_limit_bytes_stored"],
    }
    differences = {
        field: {"expected": value, "actual": actual[field]}
        for field, value in expected.items() if value != actual[field]
    }
    if differences:
        raise CaptureMismatch(differences)


# UR-281 break TestCase 400dc42e-3fca-45a7-ade6-404b6f358c67.
def test_attachment_upload_atomic_break(capture, actual):
    altered = deepcopy(capture)
    altered["rest"]["one_invalid_file_refused_entire_batch"] = False
    try:
        test_attachment_upload_replay(altered, actual)
    except CaptureMismatch as mismatch:
        assert mismatch.differences == {ATOMIC_FIELD: {"expected": False, "actual": True}}, mismatch
        return
    raise AssertionError(f"Replay failed to identify altered field {ATOMIC_FIELD}.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--break-expectation", choices=("atomic-batch-refusal",))
    args = parser.parse_args()
    capture = load_capture()
    dsn = projects.fixture_connection()
    byte_limit = capture["configured_max_bytes"]
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-attachment-upload-") as directory, sync_playwright() as runtime, \
            projects.database_fixture(dsn) as (schema, app_dsn), patch.object(projects, "prepare_server", prepare_identities):
        seed(dsn, schema, byte_limit)
        with projects.running_server(Path(directory), password, app_dsn) as base:
            with runtime.chromium.launch() as browser:
                actual = observe_target(browser, base, password, dsn, schema, byte_limit)
    if args.break_expectation:
        test_attachment_upload_atomic_break(capture, actual)
        print(f"Attachment upload replay detected the changed legacy field {ATOMIC_FIELD}.")
    else:
        test_attachment_upload_replay(capture, actual)
        print("Attachment upload replay matched the approved legacy observations and target access assertions.")


if __name__ == "__main__":
    main()
