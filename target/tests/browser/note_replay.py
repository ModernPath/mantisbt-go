"""Compare browser note editing, visibility and deletion with pinned MantisBT captures."""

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
        super().__init__(f"Legacy note replay mismatch: {differences}")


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


LIFECYCLE_CAPTURES = {
    "visibility": (
        "note-visibility-legacy.json",
        "0ccaf69ca4293cc1d5931ae912da2edc2538e7c8481f75b97882dfe423182443",
        "private-peer-access",
    ),
    "delete": (
        "note-delete-legacy.json",
        "bfbd4a661ef09c9bc087fc63ea806c9178d2dea34ee7691b15a442143d9921fe",
        "deleted-note-exists",
    ),
}
VISIBILITY_PEER_FIELD = "transitions.make_private.peer_can_read_after"
DELETE_EXISTS_FIELD = "delete.stored_note_exists"
LIFECYCLE_NOTE = "94500000-0000-4000-8000-000000000003"
SIBLING_NOTE = "94500000-0000-4000-8000-000000000004"
NOTE_ALIAS = 945301
ACTOR_ALIAS = 945302
MAINTAINER = "fixture-note-maintainer"
ORDINARY_PEER = "fixture-note-reader"
LIFECYCLE_BODY = "Unique Juniper Larkspur note"
SIBLING_BODY = "Independent sibling conversation"
LINKED_FILE = "94500000-0000-4000-8000-000000000005"
SIBLING_FILE = "94500000-0000-4000-8000-000000000006"
ISSUE_FILE = "94500000-0000-4000-8000-000000000007"
MISSING_FILE = "94500000-0000-4000-8000-000000000008"
FILES = {
    LINKED_FILE: ("linked-note.txt", b"Original linked note bytes\n"),
    SIBLING_FILE: ("sibling-note.txt", b"Independent sibling bytes\n"),
    ISSUE_FILE: ("issue-level.txt", b"Independent issue bytes\n"),
}


def prepare_server_with_lifecycle_roles(directory, password):
    binary, accounts, cert, key = journey.prepare_server_with_peer(directory, password)
    identities = json.loads(accounts.read_text())
    for actor, username, name in [
        (MAINTAINER, "note-maintainer", "Note Maintainer"),
        (ORDINARY_PEER, "note-reader", "Note Reader"),
    ]:
        identities.append({**identities[0], "id": actor, "username": username, "display_name": name})
    accounts.write_text(json.dumps(identities))
    return binary, accounts, cert, key


def seed_lifecycle_fixture(dsn, schema, action):
    journey.seed(dsn, schema)
    related = [(LINKED_FILE, LIFECYCLE_NOTE)]
    if action == "delete":
        related.extend([(SIBLING_FILE, SIBLING_NOTE), (ISSUE_FILE, None)])
    values = []
    for file_id, note_id in related:
        name, content = FILES[file_id]
        owner = f"'{note_id}'" if note_id else "NULL"
        values.append(
            f"('{file_id}', '{journey.ISSUE}', {owner}, '{journey.AUTHOR}', '{name}', "
            f"'text/plain', decode('{content.hex()}', 'hex'), {len(content)})"
        )
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO project_members (project_id, actor_id, role_level)
        VALUES ('{projects.PUBLIC_PROJECT}', '{MAINTAINER}', 55),
               ('{projects.PUBLIC_PROJECT}', '{ORDINARY_PEER}', 25);
        INSERT INTO legacy_actor_aliases (legacy_actor_id, actor_id)
        VALUES ({ACTOR_ALIAS}, '{journey.AUTHOR}');
        INSERT INTO issue_notes (id, issue_id, author_id, legacy_note_id, note, visibility, created_at)
        VALUES ('{LIFECYCLE_NOTE}', '{journey.ISSUE}', '{journey.AUTHOR}', {NOTE_ALIAS},
                '{LIFECYCLE_BODY}', '{"public" if action == "delete" else "private"}', statement_timestamp());
    """)
    if action == "visibility":
        projects.psql(dsn, f"""
            UPDATE {schema}.project_members SET role_level = 40
            WHERE project_id = '{projects.PUBLIC_PROJECT}' AND actor_id = '{journey.AUTHOR}';
        """)
    if action == "delete":
        projects.psql(dsn, f"""
            SET search_path TO {schema};
            UPDATE project_members SET role_level = 70
            WHERE project_id = '{projects.PUBLIC_PROJECT}' AND actor_id = '{journey.PEER}';
            INSERT INTO issue_notes (id, issue_id, author_id, note, visibility, created_at)
            VALUES ('{SIBLING_NOTE}', '{journey.ISSUE}', '{MAINTAINER}', '{SIBLING_BODY}',
                    'public', statement_timestamp());
        """)
    # Keep attachment fixture setup here so the Epic 946 schema can be bound
    # without changing replay observations or bypassing the real reader.
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        INSERT INTO issue_attachments
            (id, issue_id, note_id, uploader_id, filename, media_type, bytes, byte_count)
        VALUES {", ".join(values)};
    """)


def workspace_urls(base):
    scope = base + "/workspace?" + urlencode({"project": projects.PUBLIC_PROJECT})
    return scope, scope + "&" + urlencode({"issue": journey.ISSUE})


def note_is_visible(page, issue_url):
    response = page.goto(issue_url)
    assert response.status == 200
    expect(page.locator("#issue-inspector h2")).to_have_text("Note journey issue")
    note = page.locator(f'#issue-inspector [data-imported-note-id="{LIFECYCLE_NOTE}"]')
    if not note.is_visible():
        return False
    expect(note.locator("[data-imported-note-body]")).to_have_text(LIFECYCLE_BODY)
    return True


def temporary_match(page, base, **filters):
    # This is the same normal GET endpoint used by the Temporary search form.
    # A note-author selector uses the fixture's explicit legacy actor alias.
    query = urlencode({"project": projects.PUBLIC_PROJECT, **filters})
    endpoint = base + "/workspace/search?" + query
    with page.expect_response(lambda response: response.url == endpoint) as observed:
        page.goto(endpoint)
    submitted = observed.value
    assert submitted.status == 303, submitted.status
    location = urlsplit(submitted.headers["location"])
    assert location.path == "/workspace"
    assert parse_qs(location.query)["view"] == ["temporary"]
    assert parse_qs(location.query)["project"] == [projects.PUBLIC_PROJECT]
    expect(page.locator("#issue-queue")).to_be_visible()
    return page.locator(f'#issue-queue tbody tr[data-issue-id="{journey.ISSUE}"]').count() == 1


def open_note_action(page, base, issue_url, action, label):
    path = f"/workspace/api/issues/{journey.ISSUE}/notes/{LIFECYCLE_NOTE}/{action}"
    assert note_is_visible(page, issue_url)
    note = page.locator(f'#issue-inspector [data-imported-note-id="{LIFECYCLE_NOTE}"]')
    link = note.get_by_role("link", name=label, exact=True)
    expect(link).to_have_attribute("href", path)
    link.click()
    expect(page).to_have_url(base + path)
    form = page.locator(f"#note-{action}-form")
    expect(form).to_be_visible()
    return path, form


def submit_note_action(page, base, path, form, label):
    with page.expect_response(
        lambda response: response.url == base + path and response.request.method == "POST"
    ) as submitted:
        form.get_by_role("button", name=label, exact=True).click()
    response = submitted.value
    assert response.status == 303, response.status
    destination = urlsplit(response.headers["location"])
    assert destination.path == "/workspace"
    assert parse_qs(destination.query) == {
        "project": [projects.PUBLIC_PROJECT], "issue": [journey.ISSUE],
    }
    expect(page.locator("#issue-inspector h2")).to_have_text("Note journey issue")
    return response.status


def change_note_visibility(page, base, issue_url, value):
    path, form = open_note_action(page, base, issue_url, "visibility", "Change visibility")
    form.locator('select[name="visibility"]').select_option(value)
    submit_note_action(page, base, path, form, "Save visibility")


def file_response(page, base, file_id):
    return page.request.get(
        f"{base}/workspace/api/issues/{journey.ISSUE}/attachments/{file_id}/content",
        max_redirects=0,
    )


def assert_original_file(page, base, file_id):
    response = file_response(page, base, file_id)
    assert response.status == 200, (file_id, response.status)
    assert response.body() == FILES[file_id][1], file_id


def lifecycle_snapshot(dsn, schema):
    result = projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'issue', (SELECT to_jsonb(i) FROM {schema}.issues i WHERE i.id = '{journey.ISSUE}'),
            'note', (SELECT to_jsonb(n) FROM {schema}.issue_notes n WHERE n.id = '{LIFECYCLE_NOTE}'),
            'activity', (SELECT COALESCE(jsonb_agg(a ORDER BY a.id), '[]'::jsonb)
                FROM {schema}.issue_note_activity a WHERE a.issue_id = '{journey.ISSUE}'),
            'attachments', (SELECT COALESCE(jsonb_agg(f ORDER BY f.id), '[]'::jsonb)
                FROM {schema}.issue_attachments f WHERE f.issue_id = '{journey.ISSUE}')
        );
    """)
    return json.loads(result)


def visibility_observation(author, peer, maintainer, base):
    scope, issue_url = workspace_urls(base)
    assert not note_is_visible(peer, issue_url)
    assert file_response(peer, base, LINKED_FILE).status == 404
    for page in (author, maintainer):
        assert note_is_visible(page, issue_url)
        assert_original_file(page, base, LINKED_FILE)

    change_note_visibility(author, base, issue_url, "public")
    visible_while_public = note_is_visible(peer, issue_url)
    matched_while_public = temporary_match(peer, base, search=LIFECYCLE_BODY)
    journey.search(peer, base, scope, LIFECYCLE_BODY, temporary=False, matches=False)
    assert_original_file(peer, base, LINKED_FILE)
    for page in (author, maintainer):
        assert note_is_visible(page, issue_url)

    change_note_visibility(author, base, issue_url, "private")
    visible_after_privatization = note_is_visible(peer, issue_url)
    matched_after_privatization = temporary_match(peer, base, search=LIFECYCLE_BODY)
    assert file_response(peer, base, LINKED_FILE).status == 404
    for page in (author, maintainer):
        assert note_is_visible(page, issue_url)
        assert temporary_match(page, base, search=LIFECYCLE_BODY)
        assert_original_file(page, base, LINKED_FILE)
    journey.search(author, base, scope, LIFECYCLE_BODY, temporary=False, matches=False)
    return {
        "make_public.peer_can_read": visible_while_public,
        VISIBILITY_PEER_FIELD: visible_after_privatization,
        "transitions.make_private.peer_search_match_before": matched_while_public,
        "transitions.make_private.peer_search_match_after": matched_after_privatization,
    }


def delete_observation(author, remover, maintainer, ordinary_peer, base, dsn, schema):
    scope, issue_url = workspace_urls(base)
    selectors = [
        {"search": LIFECYCLE_BODY},
        {"search": str(NOTE_ALIAS)},
        {"note_user_id[]": str(ACTOR_ALIAS)},
    ]
    for selector in selectors:
        assert temporary_match(ordinary_peer, base, **selector), selector
    for page in (author, remover, maintainer, ordinary_peer):
        assert note_is_visible(page, issue_url)
        assert_original_file(page, base, LINKED_FILE)

    before = lifecycle_snapshot(dsn, schema)
    _, form = open_note_action(remover, base, issue_url, "delete", "Remove note")
    form.get_by_role("link", name="Cancel", exact=True).click()
    assert note_is_visible(remover, issue_url)
    assert lifecycle_snapshot(dsn, schema) == before
    assert_original_file(remover, base, LINKED_FILE)

    path, form = open_note_action(remover, base, issue_url, "delete", "Remove note")
    confirmed = submit_note_action(remover, base, path, form, "Remove note") == 303
    after = lifecycle_snapshot(dsn, schema)
    note = after["note"]
    # Retaining a scrubbed alias tombstone is allowed. The live note must be gone.
    live_note_exists = note is not None and bool(note["note"])
    if note is not None:
        assert note["legacy_note_id"] == NOTE_ALIAS, note
    file_removed = all(file["id"] != LINKED_FILE for file in after["attachments"])
    assert file_removed
    events = [event for event in after["activity"] if event["event_type"] == "note_deleted"]
    assert len(events) == 1 and events[0]["actor_id"] == journey.PEER, events

    # Lower the deletion actor below the configured private threshold while
    # retaining issue access. Their deletion event should still be readable.
    projects.psql(dsn, f"""
        UPDATE {schema}.project_members SET role_level = 25
        WHERE project_id = '{projects.PUBLIC_PROJECT}' AND actor_id = '{journey.PEER}';
    """)
    statuses = {}
    for key, page in (
        ("author", author),
        ("peer", ordinary_peer),
        ("privileged", maintainer),
        ("deleter", remover),
    ):
        assert not note_is_visible(page, issue_url)
        deleted = file_response(page, base, LINKED_FILE)
        missing = file_response(page, base, MISSING_FILE)
        assert deleted.status == missing.status == 404
        assert deleted.body() == missing.body()
        statuses[key] = deleted.status
        assert_original_file(page, base, SIBLING_FILE)
        assert_original_file(page, base, ISSUE_FILE)
        activity = page.locator('#issue-inspector [data-issue-history] [data-history-type="note_deleted"]')
        expect(activity).to_have_count(0 if key == "peer" else 1)
        if key != "peer":
            expect(activity).to_contain_text("note-peer")
            expect(activity.locator("a")).to_have_count(0)
            for private_value in (LIFECYCLE_NOTE, LIFECYCLE_BODY, LINKED_FILE, FILES[LINKED_FILE][0]):
                assert private_value not in activity.evaluate("(event) => event.outerHTML")
        for selector in selectors:
            assert not temporary_match(page, base, **selector), (key, selector)
    journey.search(ordinary_peer, base, scope, LIFECYCLE_BODY, temporary=False, matches=False)

    # The deletion actor exception is subordinate to current issue access.
    projects.psql(dsn, f"""
        UPDATE {schema}.issues SET visibility = 'private' WHERE id = '{journey.ISSUE}';
    """)
    unavailable = remover.request.get(base + f"/workspace/api/issues/{journey.ISSUE}", max_redirects=0)
    assert unavailable.status == 404, unavailable.status
    assert "note_deleted" not in unavailable.text()
    return {
        "delete.confirmed": confirmed,
        DELETE_EXISTS_FIELD: live_note_exists,
        "linked_attachment.note_delete_removed_attachment_row": file_removed,
        "linked_attachment.deleted_download_http": {
            key: statuses[key] for key in ("author", "peer", "privileged")
        },
    }


def visibility_projection(capture):
    state = capture["transitions"]["make_private"]
    return {
        "make_public.peer_can_read": capture["make_public"]["peer_can_read"],
        VISIBILITY_PEER_FIELD: state["peer_can_read_after"],
        "transitions.make_private.peer_search_match_before": state["peer_search_match_before"],
        "transitions.make_private.peer_search_match_after": state["peer_search_match_after"],
    }


def delete_projection(capture):
    return {
        "delete.confirmed": capture["delete"]["confirmed"],
        DELETE_EXISTS_FIELD: capture["delete"]["stored_note_exists"],
        "linked_attachment.note_delete_removed_attachment_row": capture["linked_attachment"][
            "note_delete_removed_attachment_row"
        ],
        "linked_attachment.deleted_download_http": capture["linked_attachment"]["deleted_download_http"],
    }


def compare_lifecycle(expected, actual):
    differences = {
        field: {"expected": value, "actual": actual[field]}
        for field, value in expected.items()
        if actual[field] != value
    }
    if differences:
        raise CaptureMismatch(differences)


# U3 criterion e14ab00d-f512-54fc-9383-03e4c62f9935,
# TestCase 624472a1-68f6-4b16-b3a5-32fe4cd42e69.
def test_note_visibility_replay(author, peer, maintainer, base, capture):
    compare_lifecycle(visibility_projection(capture), visibility_observation(author, peer, maintainer, base))


# U4 criterion ec35fbb1-35d8-54c6-9952-ab694058a4d8,
# TestCase 1cd87e46-617d-4fb0-91fb-fd117d3dce37.
def test_note_delete_replay(author, remover, maintainer, ordinary_peer, base, dsn, schema, capture):
    compare_lifecycle(delete_projection(capture), delete_observation(
        author, remover, maintainer, ordinary_peer, base, dsn, schema
    ))


def expect_lifecycle_break(replay, field):
    try:
        replay()
    except CaptureMismatch as mismatch:
        assert mismatch.differences == {field: {"expected": True, "actual": False}}, mismatch
        return
    raise AssertionError(f"Replay accepted a capture with the wrong {field}")


# TestCase f4cc2bdc-ca1e-4090-ab67-3660787a2cca.
def test_note_visibility_replay_break(author, peer, maintainer, base, capture):
    altered = deepcopy(capture)
    altered["transitions"]["make_private"]["peer_can_read_after"] = True
    expect_lifecycle_break(
        lambda: test_note_visibility_replay(author, peer, maintainer, base, altered),
        VISIBILITY_PEER_FIELD,
    )


# TestCase 4f2c1681-226f-4e7a-a427-7f5cf99254b2.
def test_note_delete_replay_break(author, remover, maintainer, ordinary_peer, base, dsn, schema, capture):
    altered = deepcopy(capture)
    altered["delete"]["stored_note_exists"] = True
    expect_lifecycle_break(
        lambda: test_note_delete_replay(author, remover, maintainer, ordinary_peer, base, dsn, schema, altered),
        DELETE_EXISTS_FIELD,
    )


def run_lifecycle(action, path, break_expectation):
    name, digest, valid_break = LIFECYCLE_CAPTURES[action]
    if break_expectation is not None and break_expectation != valid_break:
        raise ValueError(f"{action} replay needs --break-expectation {valid_break}")
    path = path or CAPTURE_PATH.with_name(name)
    payload = path.read_bytes()
    if sha256(payload).hexdigest() != digest:
        raise ValueError(f"Observation differs from the agreed {action} capture: {path}")
    capture = json.loads(payload)
    if capture["legacy_reference"] != LEGACY_REFERENCE:
        raise ValueError(f"Unexpected legacy reference: {capture['legacy_reference']}")

    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix=f"mantis-note-{action}-replay-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", prepare_server_with_lifecycle_roles),
    ):
        seed_lifecycle_fixture(dsn, schema, action)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                pages = []
                for username, name in [
                    (journey.AUTHOR_USERNAME, "Pilot Reporter"),
                    ("note-peer", "Note Peer"),
                    ("note-maintainer", "Note Maintainer"),
                    ("note-reader", "Note Reader"),
                ]:
                    page = browser.new_context(ignore_https_errors=True).new_page()
                    journey.sign_in(page, base, password, username, name)
                    pages.append(page)
                if action == "visibility":
                    test = test_note_visibility_replay_break if break_expectation else test_note_visibility_replay
                    test(*pages[:3], base, capture)
                else:
                    test = test_note_delete_replay_break if break_expectation else test_note_delete_replay
                    test(*pages, base, dsn, schema, capture)
            finally:
                browser.close()
    if break_expectation:
        field = VISIBILITY_PEER_FIELD if action == "visibility" else DELETE_EXISTS_FIELD
        print(f"Note {action} replay detected the changed legacy field {field}.")
    else:
        print(f"Note {action} replay matched the approved legacy fields and passed target assertions.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", choices=["edit", "visibility", "delete"], default="edit")
    parser.add_argument("--capture", type=Path)
    parser.add_argument("--break-expectation", choices=["acting-editor", "private-peer-access", "deleted-note-exists"])
    arguments = parser.parse_args()
    if arguments.case != "edit":
        run_lifecycle(arguments.case, arguments.capture, arguments.break_expectation)
        return
    if arguments.break_expectation not in (None, "acting-editor"):
        parser.error("edit replay needs --break-expectation acting-editor")
    capture = load_capture(arguments.capture or CAPTURE_PATH)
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
