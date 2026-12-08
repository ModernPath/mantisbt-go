"""Exercise project selection and reporting in a real browser over HTTPS."""

from contextlib import contextmanager
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import tempfile
import time
from urllib.parse import parse_qs, urlsplit, urlunsplit

from playwright.sync_api import expect, sync_playwright


TARGET = Path(__file__).resolve().parents[2]
PRIVATE_PROJECT = "11111111-1111-4111-8111-111111111111"
PUBLIC_PROJECT = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
CATEGORY = "22222222-2222-4222-8222-222222222222"


def fixture_connection():
    dsn = os.environ.get("MANTIS_PILOT_PG_DSN", "")
    if not re.fullmatch(r"postgres(?:ql)?://postgres@127\.0\.0\.1:[0-9]{1,5}/postgres\?sslmode=disable", dsn):
        raise SystemExit("Set MANTIS_PILOT_PG_DSN to the disposable loopback PostgreSQL URI shown in README.md.")
    return dsn


def psql(dsn, sql):
    result = subprocess.run(
        ["psql", "-XAt", "-v", "ON_ERROR_STOP=1", dsn],
        input=sql,
        capture_output=True,
        text=True,
        timeout=15,
    )
    if result.returncode:
        raise RuntimeError(result.stderr.strip())
    return result.stdout.strip()


@contextmanager
def database_fixture(dsn):
    version = int(psql(dsn, "SHOW server_version_num;"))
    if version // 10000 != 16:
        raise RuntimeError("The browser fixture requires PostgreSQL 16.")

    schema = "browser_pilot_" + secrets.token_hex(8)
    role = schema + "_app"
    migrator = schema + "_migrator"
    psql(dsn, f"BEGIN; CREATE ROLE {role} LOGIN; CREATE ROLE {migrator} LOGIN; "
              f"CREATE SCHEMA {schema} AUTHORIZATION {migrator}; COMMIT;")
    parsed = urlsplit(dsn)
    migration_dsn = urlunsplit(parsed._replace(
        netloc=f"{migrator}@{parsed.hostname}:{parsed.port}",
        query=f"sslmode=disable&search_path={schema}",
    ))
    try:
        with tempfile.TemporaryDirectory(prefix="mantis-browser-migrate-") as directory:
            binary = build_application(Path(directory))
            subprocess.run(
                [binary, "migrate", "apply"],
                env=dict(os.environ, MANTIS_MIGRATION_DATABASE_URL=migration_dsn,
                         MANTIS_APPLICATION_SCHEMA=schema),
                check=True,
                timeout=60,
                stdout=subprocess.DEVNULL,
            )
        psql(
            urlunsplit(urlsplit(migration_dsn)._replace(query="sslmode=disable")),
            f"""
            SET search_path TO {schema};
            GRANT USAGE ON SCHEMA {schema} TO {role};
            GRANT SELECT ON ALL TABLES IN SCHEMA {schema} TO {role};
            REVOKE SELECT ON issue_note_revisions FROM {role};
            REVOKE SELECT ON issue_attachment_source_aliases FROM {role};
            REVOKE SELECT ON issue_relationship_import_rows, issue_relationship_quarantine FROM {role};
            GRANT INSERT (source_issue_id,target_issue_id,relationship_type), UPDATE (relationship_type,version), DELETE ON issue_relationships TO {role};
            GRANT INSERT ON issue_relationship_activity TO {role};
            GRANT EXECUTE ON FUNCTION issue_relationship_pair_quarantined(uuid,uuid) TO {role};
            GRANT EXECUTE ON FUNCTION issue_dependency_has_unknown_relationship(uuid) TO {role};
            REVOKE SELECT ON issue_changes, issue_change_fields, issue_field_revisions, issue_lifecycle_events FROM {role};
            REVOKE SELECT ON issue_move_events, issue_duplicate_events FROM {role};
            GRANT UPDATE (summary,description,steps,additional_information,priority,assignee_id,status,legacy_status,resolution,legacy_resolution,write_revision) ON issues TO {role};
            GRANT UPDATE (project_id,category_id,version,fixed_in_version,target_version) ON issues TO {role};
            GRANT INSERT (issue_id,actor_id) ON issue_monitors TO {role};
            GRANT INSERT (issue_id,legacy_field_id,value,choices,epoch_date), DELETE ON issue_custom_filter_values TO {role};
            GRANT EXECUTE ON FUNCTION append_issue_change(uuid,bigint,text,timestamptz,jsonb,jsonb) TO {role};
            GRANT EXECUTE ON FUNCTION append_issue_lifecycle_event(uuid,bigint,text) TO {role};
            GRANT EXECUTE ON FUNCTION append_issue_move_event(uuid,bigint,uuid,uuid) TO {role};
            GRANT EXECUTE ON FUNCTION append_issue_duplicate_event(uuid,uuid,uuid,bigint) TO {role};
            GRANT INSERT ON issues, issue_history, issue_submission_receipts TO {role};
            GRANT UPDATE (updated_at) ON issues TO {role};
            GRANT INSERT (issue_id, author_id, note, visibility, created_at) ON issue_notes TO {role};
            GRANT INSERT ON issue_note_activity, issue_note_receipts TO {role};
            GRANT INSERT ON issue_attachments, issue_attachment_activity, issue_attachment_upload_receipts TO {role};
            GRANT INSERT ON issue_note_revisions TO {role};
            GRANT UPDATE (note, visibility, version, edited_at, retired_at) ON issue_notes TO {role};
            GRANT DELETE ON issue_attachments TO {role};
            GRANT INSERT (actor_id, scope, filter), UPDATE (filter) ON workspace_working_filters TO {role};
            GRANT INSERT, UPDATE, DELETE ON actor_preferences TO {role};
            GRANT INSERT, UPDATE ON account_recovery_profiles TO {role};
            GRANT INSERT, UPDATE ON account_recovery_tokens TO {role};
            GRANT INSERT, UPDATE, DELETE ON workspace_named_filters TO {role};
            GRANT INSERT, UPDATE, DELETE ON scoped_reporting_settings TO {role};
            GRANT INSERT, UPDATE, DELETE ON project_categories, project_versions, custom_fields, project_custom_fields TO {role};
            GRANT INSERT, UPDATE, DELETE ON project_members TO {role};
            GRANT INSERT, UPDATE, DELETE ON workflow_policies TO {role};
            GRANT USAGE ON ALL SEQUENCES IN SCHEMA {schema} TO {role};
            GRANT INSERT, DELETE, UPDATE (last_used_at) ON api_tokens TO {role};
            INSERT INTO projects
                (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility)
            VALUES
                ('{PRIVATE_PROJECT}', 'Private Intake', true, false, 'triage', 'unresolved', 'private'),
                ('{PUBLIC_PROJECT}', 'Public Intake', true, true, 'new', 'open', 'public');
            INSERT INTO project_members (project_id, actor_id)
            VALUES ('{PRIVATE_PROJECT}', 'fixture-pilot');
            INSERT INTO project_categories (id, project_id, name, enabled, default_handler_id)
            VALUES ('{CATEGORY}', '{PUBLIC_PROJECT}', 'General', true, NULL);
            """,
        )
        app_dsn = urlunsplit(parsed._replace(
            netloc=f"{role}@{parsed.hostname}:{parsed.port}",
            query=f"sslmode=disable&search_path={schema}",
        ))
        yield schema, app_dsn
    finally:
        psql(dsn, f"DROP SCHEMA {schema} CASCADE; DROP ROLE {role}; DROP ROLE {migrator};")


def build_application(directory):
    binary = directory / "mantis"
    subprocess.run(["go", "build", "-o", binary, "./cmd/mantis"], cwd=TARGET, check=True, timeout=120)
    return binary


def prepare_server(directory, password):
    binary = build_application(directory)
    accounts = directory / "accounts.json"
    cert = directory / "localhost.crt"
    key = directory / "localhost.key"
    with accounts.open("w") as output:
        subprocess.run(
            ["go", "run", "./tests/browser/testdata/account.go"],
            cwd=TARGET,
            env=dict(os.environ, MANTIS_PILOT_BROWSER_PASSWORD=password),
            stdout=output,
            check=True,
            timeout=30,
        )
    subprocess.run(
        [
            "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
            "-subj", "/CN=localhost", "-keyout", key, "-out", cert,
        ],
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        check=True,
        timeout=15,
    )
    return binary, accounts, cert, key


@contextmanager
def running_server(directory, password, app_dsn):
    binary, accounts, cert, key = prepare_server(directory, password)
    with socket.socket() as reservation:
        reservation.bind(("127.0.0.1", 0))
        port = reservation.getsockname()[1]
    authority = f"127.0.0.1:{port}"
    schema, = parse_qs(urlsplit(app_dsn).query)["search_path"]
    with (directory / "server.log").open("w+") as log:
        proc = subprocess.Popen(
            [
                binary, "-listen", authority, "-authority", authority,
                "-tls-cert", cert, "-tls-key", key, "-accounts", accounts,
            ],
            env=dict(os.environ, MANTIS_PILOT_DATABASE_URL=app_dsn,
                     MANTIS_APPLICATION_SCHEMA=schema),
            stdout=log,
            stderr=log,
        )
        try:
            deadline = time.monotonic() + 10
            while proc.poll() is None and time.monotonic() < deadline:
                with socket.socket() as test:
                    test.settimeout(0.2)
                    if test.connect_ex(("127.0.0.1", port)) == 0:
                        break
                time.sleep(0.05)
            else:
                log.seek(0)
                raise RuntimeError(f"Pilot HTTPS server did not start.\n{log.read()}")
            yield f"https://{authority}"
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


# UR-267 TestCase ac509cbf-821d-45a3-8b0b-ad61af866618.
def test_project_navigation(page, context, base, password, dsn, schema):
    private_url = base + "/workspace?project=" + PRIVATE_PROJECT
    public_url = base + "/workspace?project=" + PUBLIC_PROJECT
    page.goto(base + "/workspace")
    expect(page).to_have_url(base + "/workspace/sign-in")
    page.get_by_label("Username").fill("pilot")
    page.get_by_label("Password").fill(password)
    page.get_by_role("button", name="Sign in").click()
    expect(page).to_have_url(base + "/workspace")
    expect(page.locator("#current-account")).to_have_text("Pilot Reporter")

    cookies = context.cookies()
    page.get_by_role("link", name="Choose project").click()
    with page.expect_response(base + f"/workspace/projects/{PRIVATE_PROJECT}/select") as selection:
        page.get_by_role("link", name="Private Intake").click()
    assert selection.value.status == 303
    assert selection.value.headers["location"] == f"/workspace?project={PRIVATE_PROJECT}"
    expect(page).to_have_url(private_url)
    expect(page.locator("#current-project")).to_have_text("Private Intake")
    page.reload()
    expect(page.locator("#current-project")).to_have_text("Private Intake")

    page.goto(public_url)
    expect(page.locator("#current-project")).to_have_text("Public Intake")
    page.go_back()
    expect(page).to_have_url(private_url)
    expect(page.locator("#current-project")).to_have_text("Private Intake")
    page.goto(public_url)
    with page.expect_navigation(url=public_url):
        page.evaluate("""() => {
            window.dispatchEvent(new PageTransitionEvent("pagehide", {persisted: true}))
            if (!document.body.hidden) throw new Error("Protected content remained visible")
            window.dispatchEvent(new PageTransitionEvent("pageshow", {persisted: true}))
        }""")
    expect(page.locator("#current-project")).to_have_text("Public Intake")

    psql(dsn, f"DELETE FROM {schema}.project_members WHERE project_id='{PRIVATE_PROJECT}';")
    page.go_back()
    expect(page).to_have_url(private_url)
    expect(page.locator("body")).to_have_text("Project unavailable.")
    assert context.cookies() == cookies, "Project selection modified browser cookies."


# SR-321 TestCase d012e9e2-6ca5-4779-8108-a724effc8976.
def test_report_persistence(page, base, dsn, schema):
    def counts():
        return psql(
            dsn,
            f"""SELECT (SELECT count(*) FROM {schema}.issues),
                       (SELECT count(*) FROM {schema}.issue_history),
                       (SELECT count(*) FROM {schema}.issue_submission_receipts);""",
        )

    public_url = base + "/workspace?project=" + PUBLIC_PROJECT
    page.goto(public_url)
    page.get_by_role("link", name="Report issue").click()
    page.get_by_label("Category").select_option(CATEGORY)
    page.get_by_label("Summary").fill(" ")
    text_fields = {
        "Description": "\nWritten through the deployed Projects provider",
        "Steps to reproduce": "\nOpen the <workspace>",
        "Additional information": "\nA retained blank line",
    }
    for label, value in text_fields.items():
        page.get_by_label(label).fill(value)
    key = page.locator('input[name="submission_key"]').input_value()
    token = page.locator('input[name="form_token"]').input_value()
    with page.expect_response(base + "/workspace/issues") as submission:
        page.get_by_role("button", name="Submit issue").click()
    assert submission.value.status == 422
    expect(page.locator('[data-error-code="summary_invalid"]')).to_be_visible()
    for label, value in text_fields.items():
        expect(page.get_by_label(label)).to_have_value(value, timeout=3000)
    assert page.locator('input[name="submission_key"]').input_value() == key
    assert page.locator('input[name="form_token"]').input_value() == token
    assert counts() == "0|0|0"
    page.get_by_label("Category").evaluate(
        """(select, value) => select.add(new Option('Ineligible fixture', value, true, true))""",
        "44444444-4444-4444-8444-444444444444",
    )
    page.get_by_label("Description").fill("")
    page.get_by_label("Steps to reproduce").fill("s" * 65536)
    page.get_by_label("Additional information").fill("a" * 65536)
    page.locator("form").evaluate("(form) => form.noValidate = true")
    with page.expect_response(base + "/workspace/issues") as submission:
        page.get_by_role("button", name="Submit issue").click()
    assert submission.value.status == 422
    assert page.locator('[role="alert"] [data-error-code]').evaluate_all(
        "(items) => items.map((item) => item.dataset.errorCode)"
    ) == ["category_invalid", "summary_invalid", "description_invalid", "steps_invalid", "additional_invalid"]
    assert counts() == "0|0|0"
    page.get_by_label("Category").select_option(CATEGORY)
    for label, value in text_fields.items():
        page.get_by_label(label).fill(value)

    invalid_summary = "First <line>\nSecond line"
    page.get_by_label("Summary").evaluate(
        """(input, value) => {
            const field = document.createElement('textarea');
            field.id = input.id;
            field.name = input.name;
            field.value = value;
            input.replaceWith(field);
        }""",
        invalid_summary,
    )
    for _ in range(2):
        with page.expect_response(base + "/workspace/issues") as submission:
            page.get_by_role("button", name="Submit issue").click()
        assert submission.value.status == 422
        expect(page.locator('[data-error-code="summary_invalid"]')).to_be_visible()
        expect(page.get_by_label("Summary")).to_have_value(invalid_summary, timeout=3000)
        assert page.locator('input[name="submission_key"]').input_value() == key
    assert counts() == "0|0|0"
    page.get_by_label("Summary").fill("Browser fixture")
    page.get_by_role("button", name="Submit issue").click()
    expect(page).to_have_url(re.compile(re.escape(public_url) + r"&issue=[0-9a-f-]{36}$"))
    issue_id = page.url.rsplit("&issue=", 1)[1]
    row = psql(
        dsn,
        f"""
        SELECT i.id, i.project_id, i.status, i.resolution, i.visibility,
               count(h.issue_id), count(r.issue_id),
               encode(convert_to(i.description, 'UTF8'), 'hex'),
               encode(convert_to(i.steps, 'UTF8'), 'hex'),
               encode(convert_to(i.additional_information, 'UTF8'), 'hex')
        FROM {schema}.issues i
        JOIN {schema}.issue_history h ON i.id=h.issue_id
        JOIN {schema}.issue_submission_receipts r ON i.id=r.issue_id
        GROUP BY i.id;
        """,
    )
    expected_text = "|".join(
        value.replace("\n", "\r\n").encode().hex() for value in text_fields.values()
    )
    assert row == f"{issue_id}|{PUBLIC_PROJECT}|new|open|public|1|1|{expected_text}", row


def main():
    dsn = fixture_connection()
    password = secrets.token_urlsafe(24)
    with tempfile.TemporaryDirectory(prefix="mantis-pilot-browser-") as directory:
        with database_fixture(dsn) as (schema, app_dsn):
            with running_server(Path(directory), password, app_dsn) as base:
                with sync_playwright() as runtime:
                    channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL")
                    browser = runtime.chromium.launch(channel=channel)
                    try:
                        context = browser.new_context(ignore_https_errors=True)
                        page = context.new_page()
                        test_project_navigation(page, context, base, password, dsn, schema)
                        test_report_persistence(page, base, dsn, schema)
                    finally:
                        browser.close()
    print("HTTPS project navigation, access revocation, cookie stability and report persistence passed.")


if __name__ == "__main__":
    main()
