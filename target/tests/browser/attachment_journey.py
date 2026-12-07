"""Exercise attachment workflows through the HTTPS workspace Inspector."""

import argparse
from copy import deepcopy
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import sys
import tempfile
from unittest.mock import patch
from urllib.parse import parse_qs, urlencode, urlsplit
from uuid import UUID

from playwright.sync_api import expect, sync_playwright

import note_journey
import projects

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "parity"))
import attachment_download as fixtures

REPORT_FILE = "synthetic-report-attachment.txt"
REPORT_BYTES = b"Synthetic attachment from the issue report form.\n"
PICKER_LIMIT = 4096
ORDINARY_ATTACHMENT = "ordinary_input.issue_level_attachment"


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


def load_form_capture():
    manifest = json.loads((fixtures.CAPTURE_DIR / "manifest.json").read_bytes())
    entry = manifest["requirements"]["UR-257-0"]
    if manifest["legacy_reference"] != fixtures.REFERENCE or (entry["capture_case"], entry["capture_result"]) != (
        "b5a83d86-fe31-4e18-8a4d-b38d4d2591f4", "3810d9ed-0726-47ea-b28d-5d12952d3c72",
    ):
        raise ValueError("Unexpected capture identity for the legacy attachment forms.")
    captures = {}
    for filename in ("report-attachment.json", "upload-widget.json", "linked-attachment.json"):
        data = (fixtures.CAPTURE_DIR / filename).read_bytes()
        if sha256(data).hexdigest() != entry["sha256"][filename]:
            raise ValueError(f"Attachment form observation differs from its manifest: {filename}")
        captures[filename] = json.loads(data)
        if captures[filename]["legacy_reference"] != fixtures.REFERENCE:
            raise ValueError(f"Unexpected attachment form reference revision: {filename}")
    return captures


def project_form_capture(captures):
    report = captures["report-attachment.json"]
    widget = captures["upload-widget.json"]
    note = captures["linked-attachment.json"]["linked_attachment"]
    return {
        **{f"{mode}.{field}": report[mode][field] for mode in ("drag_and_drop", "ordinary_input")
           for field in ("download_http", "exact_bytes", "history_actor", "issue_level_attachment")},
        **{f"report.{field}": report[field] for field in ("filename", "bytes", "sha256")},
        **{f"widget.{field}": widget[field] for field in (
            "ordinary_input_available", "stored_files", "fallback_invalid_extension_issue_created",
        )},
        **{f"linked_attachment.{field}": note[field] for field in (
            "authorized_downloads_matched_original_bytes", "filename", "bytes", "sha256",
        )},
    }


def compare_form_capture(captures, actual):
    expected = project_form_capture(captures)
    if actual.keys() != expected.keys():
        raise ValueError(f"Missing or unexpected form observation fields: {actual.keys() ^ expected.keys()}")
    differences = {field: (value, actual[field]) for field, value in expected.items() if actual[field] != value}
    if differences:
        raise fixtures.CaptureMismatch(differences)


def seed_form_policy(dsn, schema):
    projects.psql(dsn, f"""
        INSERT INTO {schema}.issue_attachment_upload_policies
            (project_id, max_file_bytes, max_files, allowed_extensions, media_types)
        VALUES ('{projects.PUBLIC_PROJECT}', {PICKER_LIMIT}, 2, ARRAY['txt'], '{{"txt":"text/plain"}}');
    """)


def open_report_form(page, base, summary):
    page.goto(base + "/workspace/issues/new?" + urlencode({"project": projects.PUBLIC_PROJECT}))
    form = page.locator('form[action="/workspace/issues"]')
    form.get_by_label("Category").select_option(projects.CATEGORY)
    form.get_by_label("Summary").fill(summary)
    form.get_by_label("Description").fill("Synthetic file submission for the pinned form comparison.")
    return form


def open_note_form(page, base, body):
    issue_url = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": note_journey.ISSUE})
    form = open_inspector(page, issue_url).locator("#note-create-form")
    form.get_by_label("Note", exact=True).fill(body)
    form.get_by_label("Visibility", exact=True).select_option("private")
    return form


def attachment_picker(form):
    picker = form.locator("fieldset[data-attachment-picker]")
    field = picker.get_by_label("Attach files", exact=True)
    expect(field).to_be_visible(timeout=5000)
    expect(field).to_have_attribute("type", "file")
    expect(field).to_have_attribute("name", "files")
    assert field.get_attribute("multiple") is not None, "The ordinary picker does not accept a file batch."
    expect(form).to_have_attribute("enctype", "multipart/form-data")
    return picker, field


def picker_select(field, name, payload):
    field.set_input_files({"name": name, "mimeType": "text/plain", "buffer": payload})


def transfer_file(picker, event, name, payload):
    picker.evaluate("""(element, {kind, name, payload}) => {
        const data = new DataTransfer();
        data.items.add(new File([new Uint8Array(payload)], name, {type: "text/plain"}));
        const event = kind === "paste"
            ? new ClipboardEvent("paste", {clipboardData: data, bubbles: true, cancelable: true})
            : new DragEvent("drop", {dataTransfer: data, bubbles: true, cancelable: true});
        element.dispatchEvent(event);
    }""", {"kind": event, "name": name, "payload": list(payload)})


def submit_parent(page, base, form, button, route):
    with page.expect_response(lambda response: response.url == base + route and response.request.method == "POST") as submitted:
        form.get_by_role("button", name=button, exact=True).click()
    return submitted.value


def destination_issue(response):
    assert response.status == 303, response.status
    destination = urlsplit(response.headers["location"])
    assert destination.path == "/workspace", destination
    query = parse_qs(destination.query)
    assert query["project"] == [projects.PUBLIC_PROJECT], query
    issue, = query["issue"]
    assert str(UUID(issue)) == issue, issue
    return issue


def stored_parent_files(dsn, schema, issue, note=None):
    assert str(UUID(issue)) == issue
    if note is not None:
        assert str(UUID(note)) == note
    note_scope = "f.note_id IS NULL" if note is None else f"f.note_id = '{note}'::uuid"
    return json.loads(projects.psql(dsn, f"""
        SELECT COALESCE(jsonb_agg(jsonb_build_object(
            'id', f.id, 'filename', f.filename, 'bytes', f.byte_count, 'payload', encode(f.bytes, 'hex'),
            'issue', f.issue_id, 'note', f.note_id, 'uploader', f.uploader_id
        ) ORDER BY f.filename), '[]'::jsonb)
        FROM {schema}.issue_attachments f
        WHERE f.issue_id = '{issue}'::uuid AND {note_scope};
    """))


def stored_activity_actors(dsn, schema, issue, note=None):
    assert str(UUID(issue)) == issue
    if note is not None:
        assert str(UUID(note)) == note
    note_scope = "note_id IS NULL" if note is None else f"note_id = '{note}'::uuid"
    return json.loads(projects.psql(dsn, f"""
        SELECT COALESCE(jsonb_agg(actor_id), '[]'::jsonb) FROM {schema}.issue_attachment_activity
        WHERE issue_id = '{issue}'::uuid AND {note_scope} AND event_type = 'attachment_uploaded';
    """))


def stored_private_note_id(dsn, schema, issue, body):
    assert str(UUID(issue)) == issue
    assert "'" not in body
    note = projects.psql(dsn, f"""
        SELECT id FROM {schema}.issue_notes WHERE issue_id = '{issue}'::uuid AND note = '{body}'
            AND visibility = 'private' AND author_id = '{note_journey.AUTHOR}';
    """)
    assert note, "The accepted note body and author were not persisted."
    assert str(UUID(note)) == note, note
    return note


def download_stored(page, base, issue, record, name, payload):
    assert record["uploader"] == note_journey.AUTHOR, record
    assert record["issue"] == issue and record["filename"] == name, record
    assert record["bytes"] == len(payload) and bytes.fromhex(record["payload"]) == payload, record
    response = page.request.get(f"{base}/workspace/api/issues/{issue}/attachments/{record['id']}/content")
    assert fixtures.matches_file(response, name, payload), (name, response.status)
    return response


def run_report_file(page, base, dsn, schema, mode):
    form = open_report_form(page, base, f"Synthetic issue report upload ({mode})")
    picker, field = attachment_picker(form)
    if mode == "drag_and_drop":
        transfer_file(picker, "drop", REPORT_FILE, REPORT_BYTES)
        expect(picker.locator("[data-attachment-selection]")).to_contain_text(REPORT_FILE)
    else:
        picker_select(field, REPORT_FILE, REPORT_BYTES)
    issue = destination_issue(submit_parent(page, base, form, "Submit issue", "/workspace/issues"))
    record, = stored_parent_files(dsn, schema, issue)
    assert stored_activity_actors(dsn, schema, issue) == [note_journey.AUTHOR]
    downloaded = download_stored(page, base, issue, record, REPORT_FILE, REPORT_BYTES)
    expect(page.locator("#issue-inspector").get_by_role("link", name=REPORT_FILE, exact=True)).to_be_visible()
    return {
        f"{mode}.download_http": downloaded.status,
        f"{mode}.exact_bytes": downloaded.body() == REPORT_BYTES,
        # Map the verified Go fixture account to its legacy fixture identity.
        f"{mode}.history_actor": "demo_reporter",
        f"{mode}.issue_level_attachment": record["note"] is None,
    }


def run_note_file(page, base, dsn, schema, mode):
    body = f"Synthetic linked note attachment ({mode})"
    form = open_note_form(page, base, body)
    picker, field = attachment_picker(form)
    if mode == "drag_and_drop":
        transfer_file(picker, "drop", fixtures.NOTE_NAME, fixtures.NOTE_BYTES)
        expect(picker.locator("[data-attachment-selection]")).to_contain_text(fixtures.NOTE_NAME)
    else:
        picker_select(field, fixtures.NOTE_NAME, fixtures.NOTE_BYTES)
    route = f"/workspace/api/issues/{note_journey.ISSUE}/notes"
    issue = destination_issue(submit_parent(page, base, form, "Add note", route))
    assert issue == note_journey.ISSUE, issue
    note = stored_private_note_id(dsn, schema, issue, body)
    record, = stored_parent_files(dsn, schema, issue, note)
    assert record["note"] == note, record
    assert stored_activity_actors(dsn, schema, issue, note) == [note_journey.AUTHOR]
    response = download_stored(page, base, issue, record, fixtures.NOTE_NAME, fixtures.NOTE_BYTES)
    return {
        "linked_attachment.authorized_downloads_matched_original_bytes": response.body() == fixtures.NOTE_BYTES,
        "linked_attachment.filename": fixtures.metadata(response)["filename"],
        "linked_attachment.bytes": len(response.body()),
        "linked_attachment.sha256": sha256(response.body()).hexdigest(),
    }


def assert_picker_boundaries(form, parent_input):
    picker, field = attachment_picker(form)
    original = parent_input.input_value()
    field.focus()
    field.press("Shift+Tab")
    form.page.keyboard.press("Tab")
    expect(field).to_be_focused()
    expect(picker).to_contain_text(str(PICKER_LIMIT))
    expect(picker).to_contain_text("2")
    feedback = picker.locator("[data-attachment-feedback]")
    selection = picker.locator("[data-attachment-selection]")
    expect(feedback).to_have_attribute("role", "status")
    picker_select(field, "too-large.txt", b"A" * (PICKER_LIMIT + 1))
    expect(feedback).not_to_have_text("")
    expect(selection).not_to_contain_text("too-large.txt")
    expect(parent_input).to_have_value(original)
    picker_select(field, "not-allowed.bin", b"A")
    expect(feedback).not_to_have_text("")
    expect(selection).not_to_contain_text("not-allowed.bin")
    expect(parent_input).to_have_value(original)
    picker_select(field, "exact-limit.txt", b"A" * PICKER_LIMIT)
    expect(selection).to_contain_text("exact-limit.txt")
    transfer_file(picker, "paste", "pasted.txt", b"A" * 19)
    expect(selection).to_contain_text("pasted.txt")
    assert field.evaluate("(input) => Array.from(input.files).map(file => file.name)") == [
        "exact-limit.txt", "pasted.txt",
    ], "Picker and paste do not use the same multipart selection."
    expect(parent_input).to_have_value(original)
# SR-340 criterion 73c6b0d2-35dd-596c-8f73-c989b0964138,
# TestCase c9253e72-bdca-47b7-ab41-2e6ac67e5972.
def test_attachment_picker_configuration(page, base, dsn, schema):
    report = open_report_form(page, base, "Synthetic configured attachment picker")
    summary = report.get_by_label("Summary").input_value()
    category = report.get_by_label("Category").input_value()
    description = report.get_by_label("Description").input_value()
    _, field = attachment_picker(report)
    picker_select(field, "mislabelled.txt", b"%PDF-1.7\n")
    refused = submit_parent(page, base, report, "Submit issue", "/workspace/issues")
    assert refused.status == 422, refused.status
    expect(page.get_by_role("alert")).to_contain_text("attachments are not allowed")
    expect(report.get_by_label("Summary")).to_have_value(summary)
    expect(report.get_by_label("Category")).to_have_value(category)
    expect(report.get_by_label("Description")).to_have_value(description)
    assert_picker_boundaries(report, report.get_by_label("Summary"))
    issue = destination_issue(submit_parent(page, base, report, "Submit issue", "/workspace/issues"))
    stored = stored_parent_files(dsn, schema, issue)
    assert {file["filename"]: file["bytes"] for file in stored} == {
        "exact-limit.txt": PICKER_LIMIT, "pasted.txt": 19,
    }, stored
    assert stored_activity_actors(dsn, schema, issue) == [note_journey.AUTHOR, note_journey.AUTHOR]
    note_body = "Synthetic configured note picker"
    note = open_note_form(page, base, note_body)
    _, field = attachment_picker(note)
    picker_select(field, "mislabelled.txt", b"%PDF-1.7\n")
    refused = submit_parent(page, base, note, "Add note", f"/workspace/api/issues/{note_journey.ISSUE}/notes")
    assert refused.status == 422, refused.status
    expect(page.get_by_role("alert")).to_contain_text("attachments are not allowed")
    note = page.locator("#note-create-form")
    expect(note.get_by_label("Note", exact=True)).to_have_value(note_body)
    expect(note.get_by_label("Visibility")).to_have_value("private")
    assert_picker_boundaries(note, note.get_by_label("Note", exact=True))
    note_issue = destination_issue(
        submit_parent(page, base, note, "Add note", f"/workspace/api/issues/{note_journey.ISSUE}/notes")
    )
    assert note_issue == note_journey.ISSUE
    note_id = stored_private_note_id(dsn, schema, note_issue, note_body)
    note_files = stored_parent_files(dsn, schema, note_issue, note_id)
    assert {file["filename"]: file["bytes"] for file in note_files} == {
        "exact-limit.txt": PICKER_LIMIT, "pasted.txt": 19,
    }, note_files
    assert stored_activity_actors(dsn, schema, note_issue, note_id) == [note_journey.AUTHOR, note_journey.AUTHOR]
    return {"widget.ordinary_input_available": True, "widget.stored_files": {
        file["filename"]: file["bytes"] for file in stored
    }}


def assert_ordinary_submissions(page, base, dsn, schema):
    invalid_summary = "Invalid fallback attachment must not create issue"
    fallback = open_report_form(page, base, invalid_summary)
    _, field = attachment_picker(fallback)
    picker_select(field, "not-allowed.bin", b"A")
    refused = submit_parent(page, base, fallback, "Submit issue", "/workspace/issues")
    assert refused.status == 422, refused.status
    invalid_count = projects.psql(dsn, f"SELECT count(*) FROM {schema}.issues WHERE summary = '{invalid_summary}';")
    assert invalid_count == "0", invalid_count

    report_summary = "Synthetic ordinary report with empty picker"
    report = open_report_form(page, base, report_summary)
    attachment_picker(report)
    issue = destination_issue(submit_parent(page, base, report, "Submit issue", "/workspace/issues"))
    assert projects.psql(dsn, f"SELECT summary FROM {schema}.issues WHERE id = '{issue}'::uuid;") == report_summary
    assert not stored_parent_files(dsn, schema, issue)
    assert not stored_activity_actors(dsn, schema, issue)

    note_body = "Synthetic ordinary note with empty picker"
    note = open_note_form(page, base, note_body)
    attachment_picker(note)
    original_issue = destination_issue(submit_parent(page, base, note, "Add note", f"/workspace/api/issues/{note_journey.ISSUE}/notes"))
    assert original_issue == note_journey.ISSUE
    note_id = stored_private_note_id(dsn, schema, original_issue, note_body)
    assert not stored_parent_files(dsn, schema, original_issue, note_id)
    assert not stored_activity_actors(dsn, schema, original_issue, note_id)
    return {"widget.fallback_invalid_extension_issue_created": invalid_count != "0"}


# UR-283 criterion ce8560fc-620f-56fc-80b5-9f4655788534,
# TestCase c59c1835-1a2f-46e4-8bf8-4485f1e992d6.
def test_attachment_form_replay(enhanced, ordinary, base, dsn, schema, captures, break_expectation):
    actual = {
        **run_report_file(enhanced, base, dsn, schema, "drag_and_drop"),
        **run_report_file(ordinary, base, dsn, schema, "ordinary_input"),
        "report.filename": REPORT_FILE,
        "report.bytes": len(REPORT_BYTES),
        "report.sha256": sha256(REPORT_BYTES).hexdigest(),
        **run_note_file(enhanced, base, dsn, schema, "drag_and_drop"),
        **test_attachment_picker_configuration(enhanced, base, dsn, schema),
        **assert_ordinary_submissions(ordinary, base, dsn, schema),
    }
    ordinary_note = run_note_file(ordinary, base, dsn, schema, "ordinary_input")
    assert all(actual[field] == value for field, value in ordinary_note.items()), ordinary_note
    if not break_expectation:
        compare_form_capture(captures, actual)
        return "Attachment forms matched the approved legacy observations and target assertions."

    # TestCase fa502dd5-e051-4184-8f23-a6ce71bb5c95 alters precisely one retained field.
    altered = deepcopy(captures)
    altered["report-attachment.json"]["ordinary_input"]["issue_level_attachment"] = False
    try:
        compare_form_capture(altered, actual)
    except fixtures.CaptureMismatch as mismatch:
        assert set(mismatch.differences) == {ORDINARY_ATTACHMENT}, mismatch.differences
        return f"Attachment form replay detected the changed legacy field {ORDINARY_ATTACHMENT}."
    raise AssertionError(f"Attachment form replay accepted an altered expected {ORDINARY_ATTACHMENT}.")


REMOVAL_FIELD = "linked_attachment.independent_removal.note_and_other_attachment_preserved"


def load_removal_capture():
    manifest = json.loads((fixtures.CAPTURE_DIR / "manifest.json").read_bytes())
    if manifest["legacy_reference"] != fixtures.REFERENCE:
        raise ValueError("The attachment manifest names a different legacy runtime revision.")
    entry = manifest["requirements"]["UR-170-0"]
    if (entry["capture_case"], entry["capture_result"]) != (
        "e9ec4b99-5eda-4952-bd5a-4534164d3e02", "cb7c8872-392d-42e2-ac77-0ca20a9d18ea"
    ):
        raise ValueError("The attachment manifest names an unapproved removal capture or result.")
    observed = {}
    for filename in ("attachment-delete.json", "independent-file-removal.json"):
        payload = (fixtures.CAPTURE_DIR / filename).read_bytes()
        if sha256(payload).hexdigest() != entry["sha256"][filename]:
            raise ValueError(f"Observation differs from the agreed UR-170-0 capture: {filename}")
        data = json.loads(payload)
        if data["legacy_reference"] != fixtures.REFERENCE:
            raise ValueError(f"Unexpected legacy capture revision: {filename}")
        observed[filename] = data
    return observed


def compare_removal_capture(capture, actual):
    removed = capture["attachment-delete.json"]
    linked = capture["independent-file-removal.json"]["linked_attachment"]["independent_removal"]
    expected = {
        "browser.confirmation_left_file_intact": removed["browser"]["confirmation_left_file_intact"],
        "deleted_bytes_return_http": removed["deleted_bytes_return_http"],
        "history_attributed_each_delete": removed["history_attributed_each_delete"],
        REMOVAL_FIELD: linked["note_and_other_attachment_preserved"],
        "linked_attachment.independent_removal.removed_download_http": linked["removed_download_http"],
        "linked_attachment.independent_removal.history_actor": {"demo_reporter": note_journey.AUTHOR_USERNAME}[linked["history_actor"]],
    }
    differences = {field: {"expected": value, "actual": actual[field]} for field, value in expected.items() if value != actual[field]}
    if differences:
        raise fixtures.CaptureMismatch(differences)


# UR-282 criterion c64d6253-2c20-5024-9dac-f3cfe3da407f,
# TestCase 7257079e-4901-4f02-bf79-b0af647ac239.
def observe_attachment_removal(author, base, password, dsn, schema):
    projects.psql(dsn, f"""UPDATE {schema}.project_members SET role_level=55
        WHERE project_id='{projects.PUBLIC_PROJECT}' AND actor_id='{note_journey.AUTHOR}';""")
    note_journey.sign_in(author, base, password, note_journey.AUTHOR_USERNAME, "Pilot Reporter")
    issue_url = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": note_journey.ISSUE})
    issue_api = base + f"/workspace/api/issues/{note_journey.ISSUE}"

    def content(file_id):
        return author.request.get(f"{issue_api}/attachments/{file_id}/content")

    def confirmation(file_id):
        inspector = open_inspector(author, issue_url)
        row = inspector.locator(f'[data-attachment-id="{file_id}"]')
        row.get_by_role("link", name="Remove attachment", exact=True).click()
        expect(author.get_by_role("heading", name="Remove attachment", exact=True)).to_be_visible()

    def submit():
        with author.expect_response(lambda response: response.request.method == "POST") as operation:
            author.get_by_role("button", name="Remove attachment", exact=True).click()
        assert operation.value.status == 303, operation.value.status
        expect(author.locator("#issue-inspector")).to_be_visible()

    confirmation(fixtures.PUBLIC_FILE)
    author.get_by_role("link", name="Cancel", exact=True).click()
    cancelled = open_inspector(author, issue_url)
    expect(cancelled.locator(f'[data-attachment-id="{fixtures.PUBLIC_FILE}"]')).to_be_visible()
    left_intact = fixtures.matches_file(content(fixtures.PUBLIC_FILE), fixtures.ISSUE_NAME, fixtures.ISSUE_BYTES)
    confirmation(fixtures.PUBLIC_FILE)
    submit()
    expect(author.locator(f'[data-attachment-id="{fixtures.PUBLIC_FILE}"]')).to_have_count(0)
    removed_issue_file = content(fixtures.PUBLIC_FILE)
    fixtures.assert_refused(removed_issue_file, 404)

    confirmation(fixtures.NOTE_FILE)
    submit()
    expect(author.locator(f'[data-attachment-id="{fixtures.NOTE_FILE}"]')).to_have_count(0)
    expect(author.locator(f'[data-attachment-id="{fixtures.IMAGE_FILE}"]')).to_be_visible()
    removed_note_file = content(fixtures.NOTE_FILE)
    fixtures.assert_refused(removed_note_file, 404)
    expect(author.locator(f'[data-imported-note-id="{fixtures.NOTE}"]')).to_be_visible()
    preserved_sibling = fixtures.matches_file(content(fixtures.IMAGE_FILE), fixtures.IMAGE_NAME, fixtures.IMAGE_BYTES, "image/png")
    api = author.request.get(issue_api)
    assert api.status == 200, api.status
    events = [entry for entry in api.json()["history"] if entry["type"] == "attachment_removed"]
    assert len(events) == 2, events
    assert all(event.get("occurred_at") for event in events), events
    expect(author.locator('[data-history-type="attachment_removed"]')).to_have_count(2)
    return {
        "browser.confirmation_left_file_intact": left_intact,
        "deleted_bytes_return_http": removed_issue_file.status,
        "history_attributed_each_delete": all(event["actor"] == note_journey.AUTHOR_USERNAME for event in events),
        REMOVAL_FIELD: preserved_sibling,
        "linked_attachment.independent_removal.removed_download_http": removed_note_file.status,
        "linked_attachment.independent_removal.history_actor": events[-1]["actor"],
    }


def test_attachment_remove_replay(capture, actual):
    compare_removal_capture(capture, actual)


def test_attachment_remove_break(capture, actual):
    altered = deepcopy(capture)
    altered["independent-file-removal.json"]["linked_attachment"]["independent_removal"]["note_and_other_attachment_preserved"] = False
    try:
        test_attachment_remove_replay(altered, actual)
    except fixtures.CaptureMismatch as mismatch:
        assert set(mismatch.differences) == {REMOVAL_FIELD}, mismatch.differences
    else:
        raise AssertionError(f"The removal replay ignored the changed legacy field {REMOVAL_FIELD}")

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("journey", choices=("inspector-download", "forms", "configured-picker", "remove"))
    parser.add_argument("--break-expectation", choices=("ordinary-picker-attachment", "sibling-preservation"))
    args = parser.parse_args()
    break_modes = {"ordinary-picker-attachment": "forms", "sibling-preservation": "remove"}
    if args.break_expectation and break_modes[args.break_expectation] != args.journey:
        parser.error("The break expectation does not match the selected journey.")
    captures = load_form_capture() if args.journey == "forms" else None
    removal_capture = load_removal_capture() if args.journey == "remove" else None
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-attachment-journey-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", fixtures.prepare_identities),
    ):
        fixtures.seed(dsn, schema)
        if args.journey in {"forms", "configured-picker"}:
            seed_form_policy(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                with (
                    browser.new_context(ignore_https_errors=True, accept_downloads=True) as author,
                    browser.new_context(ignore_https_errors=True, accept_downloads=True,
                                        java_script_enabled=args.journey != "forms") as peer,
                ):
                    if args.journey == "inspector-download":
                        test_attachment_inspector_download(author.new_page(), peer.new_page(), base, password, dsn, schema)
                        outcome = "Inspector attachment downloads, exact bytes and note visibility passed."
                    elif args.journey == "remove":
                        actual = observe_attachment_removal(author.new_page(), base, password, dsn, schema)
                        if args.break_expectation:
                            test_attachment_remove_break(removal_capture, actual)
                            outcome = f"Attachment removal replay detected the changed legacy field {REMOVAL_FIELD}."
                        else:
                            test_attachment_remove_replay(removal_capture, actual)
                            outcome = "Attachment removal replay matched the approved legacy observations and target scope assertions."
                    else:
                        enhanced = author.new_page()
                        note_journey.sign_in(enhanced, base, password, note_journey.AUTHOR_USERNAME, "Pilot Reporter")
                        if args.journey == "configured-picker":
                            test_attachment_picker_configuration(enhanced, base, dsn, schema)
                            outcome = "Configured attachment pickers passed accessibility, size and selection checks."
                        else:
                            ordinary = peer.new_page()
                            note_journey.sign_in(ordinary, base, password, note_journey.AUTHOR_USERNAME, "Pilot Reporter")
                            outcome = test_attachment_form_replay(
                                enhanced, ordinary, base, dsn, schema, captures, args.break_expectation,
                            )
            finally:
                browser.close()
    print(outcome)


if __name__ == "__main__":
    main()
