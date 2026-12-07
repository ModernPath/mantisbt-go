"""Compare browser note editing with the pinned MantisBT capture."""

import argparse
from copy import deepcopy
from hashlib import sha256
import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch
from urllib.parse import parse_qs, urlencode, urlsplit

from playwright.sync_api import expect, sync_playwright

import note_journey as journey
import projects


# UR-164-0 was captured twice at this legacy runtime revision. The procedure
# and its criterion execution are retained at 526191bc230106e6022c8a704261b5e6572671da.
LEGACY_REFERENCE = "3c2f93d64fee9783154415b1aee99f733818601e"
LEGACY_CAPTURE_DIGEST = "656b0d79f75daec5de47af30e7a33d30a7e360a5cf675f427bcd574d599b4413"
CAPTURE_PATH = Path(__file__).with_name("testdata") / "note-edit-legacy.json"
ACTOR_MAP = {"demo_reporter": journey.AUTHOR, "fixture_reviewer": journey.PEER}
TRIMMED_TEXT_FIELD = "browser.trimmed_text_persisted"
ACTING_EDITOR_FIELD = "browser.edit_event_actors[-1]"
OLD_NOTE = "94500000-0000-4000-8000-000000000002"
OLD_ORIGINAL = "Original imported note with unknown date"
OLD_CORRECTION = "Corrected imported note with unknown date"
CORRECTION = "Corrected Jasper conversation marker"


class CaptureMismatch(AssertionError):
    def __init__(self, differences):
        self.differences = differences
        super().__init__(f"Legacy note edit mismatch: {differences}")


def load_capture(path):
    payload = path.read_bytes()
    if sha256(payload).hexdigest() != LEGACY_CAPTURE_DIGEST:
        raise ValueError(f"Observation differs from the agreed UR-164-0 capture: {path}")
    capture = json.loads(payload)
    if capture["legacy_reference"] != LEGACY_REFERENCE:
        raise ValueError(f"Unexpected legacy reference: {capture['legacy_reference']}")
    return capture


def compare_capture(capture, actual):
    browser = capture["browser"]
    expected = {
        TRIMMED_TEXT_FIELD: browser["trimmed_text_persisted"],
        ACTING_EDITOR_FIELD: ACTOR_MAP[browser["edit_event_actors"][-1]],
    }
    differences = {
        field: {"expected": value, "actual": actual[field]}
        for field, value in expected.items()
        if actual[field] != value
    }
    if differences:
        raise CaptureMismatch(differences)


def seed_edit_fixture(dsn, schema):
    journey.seed(dsn, schema)
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE project_members SET role_level = 70
        WHERE project_id = '{projects.PUBLIC_PROJECT}' AND actor_id = '{journey.PEER}';
        INSERT INTO issue_notes (id, issue_id, author_id, note, visibility, created_at)
        VALUES ('{OLD_NOTE}', '{journey.ISSUE}', '{journey.AUTHOR}', '{OLD_ORIGINAL}', 'public', NULL);
    """)


def note_snapshot(dsn, schema, note_id):
    payload = projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'note', (SELECT jsonb_build_object(
                'body', n.note, 'author', n.author_id, 'created_at', n.created_at,
                'version', n.version, 'edited_at', n.edited_at
            ) FROM {schema}.issue_notes n WHERE n.id = '{note_id}'),
            'revisions', (SELECT COALESCE(jsonb_agg(jsonb_build_array(
                r.previous_body, r.body, r.actor_id
            ) ORDER BY r.version), '[]'::jsonb) FROM {schema}.issue_note_revisions r
            WHERE r.issue_id = '{journey.ISSUE}' AND r.note_id = '{note_id}'),
            'actors', (SELECT COALESCE(jsonb_agg(a.actor_id ORDER BY a.id), '[]'::jsonb)
            FROM {schema}.issue_note_activity a WHERE a.issue_id = '{journey.ISSUE}'
            AND a.note_id = '{note_id}' AND a.event_type = 'note_edited')
        );
    """)
    return json.loads(payload)


def submit_edit(page, base, note_id, original, amended):
    note = page.locator(f'#issue-inspector [data-imported-note-id="{note_id}"]')
    note.get_by_role("link", name="Edit note", exact=True).click()
    path = f"/workspace/api/issues/{journey.ISSUE}/notes/{note_id}/body"
    expect(page).to_have_url(base + path)
    form = page.locator("#note-edit-form")
    editor = form.get_by_label("Note", exact=True)
    expect(editor).to_have_value(original)
    editor.fill(f"  {amended}  ")
    with page.expect_response(
        lambda response: response.url == base + path and response.request.method == "POST"
    ) as submitted:
        form.get_by_role("button", name="Save note", exact=True).click()
    assert submitted.value.status == 303, submitted.value.status
    destination = urlsplit(submitted.value.headers["location"])
    assert destination.path == "/workspace"
    assert parse_qs(destination.query) == {
        "project": [projects.PUBLIC_PROJECT], "issue": [journey.ISSUE],
    }
    journey.expect_note(page, note_id, amended)


def edit_and_verify(page, base, dsn, schema, note_id, original, amended, *, known_date):
    note = page.locator(f'#issue-inspector [data-imported-note-id="{note_id}"]')
    initial = note_snapshot(dsn, schema, note_id)
    assert initial["note"]["body"] == original
    assert (initial["note"]["created_at"] is not None) == known_date
    rendered_date = note.locator("time")
    if known_date:
        expect(rendered_date).to_be_visible()
        original_date = rendered_date.get_attribute("datetime")
        assert original_date
    else:
        expect(note).to_contain_text("Date unavailable")
        expect(rendered_date).to_have_count(0)

    submit_edit(page, base, note_id, original, amended)
    current = note_snapshot(dsn, schema, note_id)
    assert current["note"]["author"] == initial["note"]["author"] == journey.AUTHOR
    assert current["note"]["created_at"] == initial["note"]["created_at"]
    assert current["revisions"] == [[original, amended, journey.PEER]]
    assert len(current["actors"]) == 1
    history = page.locator(f'#issue-inspector [data-history-type="note_edited"][data-note-id="{note_id}"]')
    expect(history).to_have_count(1)
    expect(history).to_contain_text("note-peer")
    if known_date:
        expect(rendered_date).to_have_attribute("datetime", original_date)
    else:
        expect(note).to_contain_text("Date unavailable")
        expect(rendered_date).to_have_count(0)

    submit_edit(page, base, note_id, amended, amended)
    assert note_snapshot(dsn, schema, note_id) == current, "Identical edit changed note state"
    expect(history).to_have_count(1)
    return current


def observe_target(reporter, editor, base, password, dsn, schema):
    issue_url = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT, "issue": journey.ISSUE})
    journey.sign_in(reporter, base, password, journey.AUTHOR_USERNAME, "Pilot Reporter")
    reporter.goto(issue_url)
    journey.post_note(reporter, base, journey.PUBLIC_NOTE, "public")
    (note_id, _, _, _), = journey.stored_notes(dsn, schema, journey.PUBLIC_NOTE)

    journey.sign_in(editor, base, password, "note-peer", "Note Peer")
    editor.goto(issue_url)
    edited = edit_and_verify(editor, base, dsn, schema, note_id, journey.PUBLIC_NOTE, CORRECTION, known_date=True)
    edit_and_verify(editor, base, dsn, schema, OLD_NOTE, OLD_ORIGINAL, OLD_CORRECTION, known_date=False)
    return {
        TRIMMED_TEXT_FIELD: edited["note"]["body"] == CORRECTION,
        ACTING_EDITOR_FIELD: edited["actors"][-1],
    }


# U2 criterion 35d87fca-60c4-5eba-ad94-d8dea4a18a49,
# TestCase a6c4266f-94f5-41cd-b5da-0b5cae71148f.
def test_note_edit_replay(reporter, editor, base, password, dsn, schema, capture):
    compare_capture(capture, observe_target(reporter, editor, base, password, dsn, schema))


# TestCase c22a06e7-a672-43ff-b89b-6b7037d6aa41.
def test_note_edit_replay_break(reporter, editor, base, password, dsn, schema, capture):
    altered = deepcopy(capture)
    altered["browser"]["edit_event_actors"][-1] = "demo_reporter"
    try:
        test_note_edit_replay(reporter, editor, base, password, dsn, schema, altered)
    except CaptureMismatch as mismatch:
        if mismatch.differences == {ACTING_EDITOR_FIELD: {"expected": journey.AUTHOR, "actual": journey.PEER}}:
            return
        raise
    raise AssertionError("Note edit replay accepted a capture with the wrong acting editor")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--capture", default=CAPTURE_PATH, type=Path)
    parser.add_argument("--break-expectation", choices=["acting-editor"])
    arguments = parser.parse_args()
    capture = load_capture(arguments.capture)
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-note-edit-replay-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", journey.prepare_server_with_peer),
    ):
        seed_edit_fixture(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                reporter = browser.new_context(ignore_https_errors=True).new_page()
                editor = browser.new_context(ignore_https_errors=True).new_page()
                test = test_note_edit_replay_break if arguments.break_expectation else test_note_edit_replay
                test(reporter, editor, base, password, dsn, schema, capture)
            finally:
                browser.close()
    if arguments.break_expectation:
        print(f"Note edit replay detected the changed legacy field {ACTING_EDITOR_FIELD}.")
    else:
        print("Note edit replay matched both approved legacy fields and passed target assertions.")


if __name__ == "__main__":
    main()
