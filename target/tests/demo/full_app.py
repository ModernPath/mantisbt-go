"""Start the full Go demo on loopback with a disposable PostgreSQL 16 fixture."""

import argparse
from contextlib import contextmanager
from html import unescape
from http.cookiejar import CookieJar
import json
import os
from pathlib import Path
import re
import secrets
import socket
import ssl
import subprocess
import tempfile
import time
from urllib.parse import urlencode, urlsplit
from urllib.request import build_opener, HTTPCookieProcessor, HTTPSHandler, ProxyHandler, Request


HERE = Path(__file__).resolve().parent
TARGET = HERE.parents[1]
SEED = HERE / "full_app_seed.sql"
POSTGRES_IMAGE = "postgres:16-alpine"
PUBLIC_PROJECT = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
CONVERSATION = "/workspace?project=c26ffd0e-222c-57e3-a066-d380ca8297b8&issue=402a653f-6881-527c-82f6-a4cb3d977bf7"
AI_SOURCE = f"/workspace?project={PUBLIC_PROJECT}&issue=06000000-0000-4000-8000-000000000221"
REPORT_ENTRY = "/workspace/report-issue"
ACCOUNTS = (
    ("legacy-fixture-manager", "pilot-manager", "Imported fixture Manager"),
    ("triage-maintainer", "triage-maintainer", "Triage maintainer"),
    ("triage-second-maintainer", "triage-second-maintainer", "Second triage maintainer"),
)
REHEARSAL_FLAGS = (
    "HISTORICAL_ATTRIBUTION", "IMPORTED_NOTES", "IMPORTED_ATTACHMENTS", "IMPORTED_INSPECTOR",
    "NOTE_CREATE", "NOTE_EDIT", "NOTE_VISIBILITY", "NOTE_DELETE", "NOTE_REVISIONS", "TEXT_FORMATTING",
    "ATTACHMENT_UPLOAD", "ATTACHMENT_REMOVE", "TRIAGE_RUNS", "TRIAGE_DECISIONS", "RELATIONSHIP",
    "NUMERIC_JUMP", "REPORT_CONTINUATION",
)


def command(*args, **kwargs):
    return subprocess.run(args, check=True, text=True, capture_output=True, timeout=120, **kwargs).stdout.strip()


@contextmanager
def database():
    owner_env = dict(os.environ, POSTGRES_PASSWORD=secrets.token_hex(24))
    container = command("docker", "run", "--rm", "--detach", "--env", "POSTGRES_PASSWORD",
                        "--label", "org.mantisbt.demo=portable-full-app", "--publish", "127.0.0.1::5432", POSTGRES_IMAGE, env=owner_env)
    try:
        address = command("docker", "port", container, "5432/tcp")
        if not re.fullmatch(r"127\.0\.0\.1:[0-9]{1,5}", address):
            raise RuntimeError("The disposable database did not publish a single loopback port")
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            probe = subprocess.run(["docker", "exec", container, "pg_isready", "-q", "-h", "127.0.0.1", "-U", "postgres"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=3)
            if probe.returncode == 0:
                break
            time.sleep(0.25)
        else:
            raise RuntimeError("The disposable PostgreSQL fixture did not start")

        schema = "browser_pilot_" + secrets.token_hex(8)
        role = schema + "_app"
        password = secrets.token_hex(24)
        seed = SEED.read_text(encoding="utf-8").replace("__DEMO_SCHEMA__", schema).replace("__DEMO_RUNTIME_ROLE__", role)
        restore = ["docker", "exec", "-i", container, "psql", "-Xq", "-U", "postgres", "--set", "ON_ERROR_STOP=1", "--single-transaction", "--file", "-"]
        command(*restore, input=f"CREATE ROLE {role} LOGIN PASSWORD '{password}';\n{seed}")
        yield f"postgresql://{role}:{password}@{address}/postgres?sslmode=disable&search_path={schema}"
    finally:
        stop = subprocess.run(["docker", "stop", "--time", "2", container], capture_output=True, timeout=20)
        if stop.returncode:
            subprocess.run(["docker", "rm", "--force", container], capture_output=True, timeout=20)


@contextmanager
def running_demo():
    with tempfile.TemporaryDirectory(prefix="mantis-public-demo-") as temporary:
        folder = Path(temporary)
        binary, accounts_path, cert, key = (folder / name for name in ("mantis", "accounts.json", "localhost.crt", "localhost.key"))
        password = secrets.token_urlsafe(24)
        command("go", "build", "-o", binary, "./cmd/mantis", cwd=TARGET)
        accounts = json.loads(command("go", "run", "./tests/browser/testdata/account.go", cwd=TARGET,
                                      env=dict(os.environ, MANTIS_PILOT_BROWSER_PASSWORD=password)))
        accounts.extend({**accounts[0], "id": actor, "username": username, "display_name": label}
                        for actor, username, label in ACCOUNTS)
        accounts_path.write_text(json.dumps(accounts), encoding="utf-8")
        command("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj", "/CN=127.0.0.1",
                "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert)
        with database() as dsn, (folder / "server.log").open("w+", encoding="utf-8") as log:
            with socket.socket() as reservation:
                reservation.bind(("127.0.0.1", 0))
                port = reservation.getsockname()[1]
            address = f"127.0.0.1:{port}"
            env = {name: value for name, value in os.environ.items() if not name.startswith("MANTIS_PILOT_")}
            env.update({f"MANTIS_PILOT_{feature}_REHEARSAL": "1" for feature in REHEARSAL_FLAGS})
            env["MANTIS_PILOT_DATABASE_URL"] = dsn
            process = subprocess.Popen([binary, "-listen", address, "-authority", address,
                                        "-tls-cert", cert, "-tls-key", key, "-accounts", accounts_path],
                                       env=env, stdout=log, stderr=log)
            try:
                deadline = time.monotonic() + 10
                while process.poll() is None and time.monotonic() < deadline:
                    with socket.socket() as probe:
                        probe.settimeout(0.2)
                        if probe.connect_ex(("127.0.0.1", port)) == 0:
                            break
                    time.sleep(0.05)
                else:
                    log.seek(0)
                    raise RuntimeError(f"The demo HTTPS server did not start.\n{log.read()}")
                yield f"https://{address}", password, cert
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait(timeout=5)


def form(html, identity):
    match = re.search(r'<form\b([^>]*)\bid="' + re.escape(identity) + r'"([^>]*)>(.*?)</form>', html, re.DOTALL)
    if match is None:
        raise RuntimeError(f"Expected form {identity}")
    attributes, body = match[1] + match[2], match[3]
    action = re.search(r'\baction="([^"]+)"', attributes)
    if action is None:
        raise RuntimeError(f"Missing action on {identity}")
    return unescape(action[1]), fields(body)


def fields(html):
    return {name: unescape(value) for name, value in re.findall(r'<input type="hidden" name="([^"]+)" value="([^"]*)"', html)}


def check(base, password, cert):
    def browser_session():
        opener = build_opener(ProxyHandler({}), HTTPCookieProcessor(CookieJar()),
                              HTTPSHandler(context=ssl.create_default_context(cafile=str(cert))))

        def visit(path, data=None):
            if not path.startswith("/workspace"):
                raise RuntimeError("Expected a local workspace path")
            headers = {} if data is None else {"Origin": base}
            encoded = None if data is None else urlencode(data).encode()
            with opener.open(Request(base + path, data=encoded, headers=headers), timeout=10) as response:
                location = response.headers.get("Location") if response.status == 202 else None
                url = urlsplit(location or response.geturl())
                return url.path + ("?" + url.query if url.query else ""), response.read().decode()

        return visit

    def require(condition, message):
        if not condition:
            raise RuntimeError(message)

    report = browser_session()
    entry, html = report(f"{REPORT_ENTRY}?project={PUBLIC_PROJECT}")
    proof = fields(html)
    require(entry == REPORT_ENTRY + "/sign-in" and "report_intent" in proof, "Report intent did not reach typed sign-in")
    report_url, html = report(entry, {**proof, "username": "pilot", "password": password})
    require(report_url == f"/workspace/issues/new?project={PUBLIC_PROJECT}" and 'id="summary"' in html,
            "Typed sign-in did not open the canonical report form")
    _, html = report("/workspace")
    jump_path, jump = form(html, "numeric-jump-form")
    _, html = report(jump_path, {**jump, "reference": "legacy issue 7601"})
    require("data-imported-note-id" in html and "data-imported-file-id" in html, "Conversation bundle was incomplete")

    lead = browser_session()
    require(lead("/workspace/sign-in", {"username": "triage-maintainer", "password": password})[0] == "/workspace",
            "Ordinary sign-in did not return to the workspace")
    _, html = lead(AI_SOURCE)
    review_path, review = form(html, "triage-review-form")
    run_url, html = lead(review_path, review)
    deadline = time.monotonic() + 8
    while 'data-triage-status="proposal"' not in html and time.monotonic() < deadline:
        time.sleep(0.1)
        _, html = lead(run_url)
    apply_path, decision = form(html, "triage-apply-form")
    _, html = lead(apply_path, {**decision, "confirm": "apply"})
    require('data-triage-status="applied"' in html, "The maintainer decision did not apply")
    print("Demo checks passed: report continuation, numeric jump, imported conversation, AI review and approval.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="Run a loopback HTTPS smoke test and exit")
    args = parser.parse_args()
    with running_demo() as (base, password, cert):
        if args.check:
            check(base, password, cert)
            return
        print(f"Sign in: {base}/workspace/sign-in\nReport entry: {base}{REPORT_ENTRY}")
        print(f"Disposable password for all fixture users: {password}")
        print("Reporter: pilot\nConversation Manager: pilot-manager\nAI maintainer: triage-maintainer")
        print(f"Imported conversation (numeric alias 7601): {base}{CONVERSATION}")
        print(f"AI source (numeric alias 6621): {base}{AI_SOURCE}")
        print("AI suggestions use a local deterministic provider. The browser uses a disposable, self-signed certificate.", flush=True)
        try:
            input("Press Enter to stop and discard the demo data. ")
        except (EOFError, KeyboardInterrupt):
            pass


if __name__ == "__main__":
    main()
