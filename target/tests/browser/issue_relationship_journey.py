"""Exercise adding and removing an issue relationship through the Inspector."""

import json
import os
from pathlib import Path
import secrets
import tempfile
from unittest.mock import patch

from playwright.sync_api import expect, sync_playwright

import issue_assignment_replay as assignment
import note_journey as journey
import projects


SOURCE = assignment.ISSUE
SIBLING = assignment.SPLIT_ISSUE
UNRELATED = "94400000-0000-4000-8000-000000000703"
HIDDEN = "94400000-0000-4000-8000-000000000704"
SOURCE_TITLE = "Relationship parent fixture"
SIBLING_TITLE = "Relationship child fixture"
UNRELATED_TITLE = "Existing related fixture"
HIDDEN_TITLE = "Private relationship fixture"


def seed(dsn, schema):
    assignment.seed(dsn, schema)
    projects.psql(dsn, f"""
        SET search_path TO {schema};
        UPDATE issues SET summary='{SOURCE_TITLE}' WHERE id='{SOURCE}';
        UPDATE issues SET summary='{SIBLING_TITLE}' WHERE id='{SIBLING}';
        INSERT INTO issues (id, project_id, category_id, reporter_id, summary,
            description, steps, additional_information, status, resolution, visibility)
        VALUES ('{UNRELATED}', '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{assignment.HANDLER}',
            '{UNRELATED_TITLE}', '', '', '', 'new', 'open', 'public'),
            ('{HIDDEN}', '{projects.PUBLIC_PROJECT}', '{projects.CATEGORY}', '{assignment.HANDLER}',
            '{HIDDEN_TITLE}', '', '', '', 'new', 'open', 'private');
        INSERT INTO issue_relationships (source_issue_id, target_issue_id, relationship_type)
        VALUES ('{SOURCE}', '{UNRELATED}', 1);
    """)


def stored_relationships(dsn, schema):
    return json.loads(projects.psql(dsn, f"""
        SELECT jsonb_build_object(
            'participants', (SELECT jsonb_agg(id ORDER BY id) FROM {schema}.issues
                WHERE id IN ('{SOURCE}', '{SIBLING}')),
            'edges', (SELECT coalesce(jsonb_agg(jsonb_build_array(
                id, source_issue_id, target_issue_id, relationship_type, version
            ) ORDER BY source_issue_id,target_issue_id), '[]'::jsonb) FROM {schema}.issue_relationships),
            'activity', (SELECT coalesce(jsonb_agg(jsonb_build_array(
                issue_id,sibling_id,actor_id,event_type,prior_kind,next_kind
            ) ORDER BY id), '[]'::jsonb) FROM {schema}.issue_relationship_activity),
            'paired_times', (SELECT bool_and(event_count=2 AND distinct_times=1) FROM (
                SELECT count(*) AS event_count,count(DISTINCT created_at) AS distinct_times
                FROM {schema}.issue_relationship_activity GROUP BY event_type
            ) events)
        );
    """))


def relationship_row(page, sibling_title, label):
    section = page.locator("[data-issue-relationships]")
    link = section.get_by_role("link", name=sibling_title, exact=True)
    expect(link).to_be_visible()
    row = section.get_by_role("listitem").filter(has=page.get_by_role("link", name=sibling_title, exact=True))
    expect(row).to_contain_text(label)
    return row


def submit_relationship(page, sibling, label, status):
    form = page.locator("[data-relationship-add]")
    form.get_by_label("Related issue ID").fill(sibling)
    form.get_by_label("Relationship type").select_option(label=label)
    with page.expect_response(lambda response: response.request.method == "POST" and response.url.endswith("/relationships")) as saved:
        form.get_by_role("button", name="Save relationship").click()
    assert saved.value.status == status, saved.value.status


def test_issue_relationship_journey(page, base, password, dsn, schema):
    username = assignment.USERNAMES[assignment.MANAGER]
    journey.sign_in(page, base, password, username, username)
    assignment.open_issue(page, base, SOURCE, SOURCE_TITLE)
    relationship_row(page, UNRELATED_TITLE, "Related to")
    initial = stored_relationships(dsn, schema)
    retained, = initial["edges"]
    assert retained[1:] == [SOURCE, UNRELATED, 1, 1], retained
    assert initial["activity"] == [], initial

    submit_relationship(page, HIDDEN, "Parent of", 404)
    expect(page.locator("#issue-inspector")).not_to_contain_text(HIDDEN_TITLE)
    assert stored_relationships(dsn, schema) == initial

    submit_relationship(page, SIBLING, "Parent of", 204)
    relationship_row(page, SIBLING_TITLE, "Parent of")
    relationship_row(page, UNRELATED_TITLE, "Related to")
    stored = stored_relationships(dsn, schema)
    edge, kept = stored["edges"]
    edge_id = edge[0]
    assert edge[1:] == [SOURCE, SIBLING, 2, 1] and edge_id != retained[0], edge
    assert kept == retained, kept
    added = [
        [SOURCE, SIBLING, assignment.MANAGER, "relationship_added", None, 2],
        [SIBLING, SOURCE, assignment.MANAGER, "relationship_added", None, 3],
    ]
    assert stored["activity"] == added and stored["paired_times"], stored

    assignment.open_issue(page, base, SIBLING, SIBLING_TITLE)
    relationship_row(page, SOURCE_TITLE, "Child of")
    assignment.open_issue(page, base, SOURCE, SOURCE_TITLE)
    submit_relationship(page, SIBLING, "Child of", 204)
    relationship_row(page, SIBLING_TITLE, "Child of")
    replacement = stored_relationships(dsn, schema)
    assert replacement["edges"] == [[edge_id, SOURCE, SIBLING, 3, 2], retained], replacement
    changed = [
        [SOURCE, SIBLING, assignment.MANAGER, "relationship_changed", 2, 3],
        [SIBLING, SOURCE, assignment.MANAGER, "relationship_changed", 3, 2],
    ]
    assert replacement["activity"] == added + changed and replacement["paired_times"], replacement
    assignment.open_issue(page, base, SIBLING, SIBLING_TITLE)
    relationship_row(page, SOURCE_TITLE, "Parent of")

    assignment.open_issue(page, base, SOURCE, SOURCE_TITLE)
    expect(page.locator('[data-history-type="relationship_added"], [data-history-type="relationship_changed"]')).to_have_count(2)

    projects.psql(dsn, f"UPDATE {schema}.issues SET visibility='private' WHERE id='{SIBLING}';")
    assignment.open_issue(page, base, SOURCE, SOURCE_TITLE)
    section = page.locator("[data-issue-relationships]")
    expect(section.get_by_role("listitem")).to_have_count(1)
    expect(section).not_to_contain_text(SIBLING_TITLE)
    expect(page.locator('[data-history-type="relationship_added"], [data-history-type="relationship_changed"]')).to_have_count(0)
    relationship_row(page, UNRELATED_TITLE, "Related to")
    assert stored_relationships(dsn, schema) == replacement

    projects.psql(dsn, f"UPDATE {schema}.issues SET visibility='public' WHERE id='{SIBLING}';")
    assignment.open_issue(page, base, SOURCE, SOURCE_TITLE)
    row = relationship_row(page, SIBLING_TITLE, "Child of")
    with page.expect_response(lambda response: response.request.method == "GET" and response.url.endswith(f"/relationships/{edge_id}/confirmation")) as opened:
        row.get_by_role("button", name=f"Remove relationship to {SIBLING_TITLE}").click()
    assert opened.value.status == 200, opened.value.status
    dialog = page.get_by_role("dialog", name="Remove relationship?")
    expect(dialog).to_be_visible()
    assert stored_relationships(dsn, schema) == replacement
    with page.expect_response(lambda response: response.request.method == "DELETE" and response.url.endswith(f"/relationships/{edge_id}")) as removed:
        dialog.get_by_role("button", name="Remove relationship", exact=True).click()
    assert removed.value.status == 204, removed.value.status
    expect(page.locator("#issue-inspector").get_by_role("heading", name=SOURCE_TITLE)).to_be_visible()
    expect(page.locator("[data-issue-relationships]").get_by_role("link", name=SIBLING_TITLE)).to_have_count(0)
    relationship_row(page, UNRELATED_TITLE, "Related to")
    assignment.open_issue(page, base, SIBLING, SIBLING_TITLE)
    expect(page.locator("[data-issue-relationships]").get_by_role("link", name=SOURCE_TITLE)).to_have_count(0)
    final = stored_relationships(dsn, schema)
    assert final["participants"] == sorted((SOURCE, SIBLING)), final
    assert final["edges"] == [retained], final
    assert final["activity"] == added + changed + [
        [SOURCE, SIBLING, assignment.MANAGER, "relationship_removed", 3, None],
        [SIBLING, SOURCE, assignment.MANAGER, "relationship_removed", 2, None],
    ] and final["paired_times"], final


def main():
    dsn = projects.fixture_connection()
    password = secrets.token_urlsafe(24)
    with (
        tempfile.TemporaryDirectory(prefix="mantis-relationship-journey-") as directory,
        projects.database_fixture(dsn) as (schema, app_dsn),
        patch.object(projects, "prepare_server", assignment.prepare_assignment_server),
    ):
        seed(dsn, schema)
        with projects.running_server(Path(directory), password, app_dsn) as base, sync_playwright() as runtime:
            browser = runtime.chromium.launch(channel=os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL"))
            try:
                page = browser.new_context(ignore_https_errors=True).new_page()
                test_issue_relationship_journey(page, base, password, dsn, schema)
            finally:
                browser.close()
    print("Inspector relationship add, replacement, visibility withdrawal and confirmed removal preserved scope and paired audit.")


if __name__ == "__main__":
    main()
