"""Replay check for UR-314-0 (Account recovery and password/email updates)."""

import argparse
import os
from playwright.sync_api import sync_playwright

# TestCase: d3273eb3-6226-4d64-abc1-f8ce236eef71


def run_replay(base_url: str, username: str, password: str, new_password: str, break_expected: bool = False) -> None:
    channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL") or None
    with sync_playwright() as p:
        browser = p.chromium.launch(channel=channel)
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()

        page.goto(f"{base_url}/workspace/account/recovery")
        page.fill("#email", "unknown-user@pilot.local")
        page.click("button[type=submit]")
        ack = page.locator("[role=status]").inner_text().strip()
        expected_ack = "If an account matches that email, a recovery link has been dispatched."
        if break_expected:
            expected_ack = "Account not found."
        assert ack == expected_ack, f"ack mismatch: actual={ack!r} expected={expected_ack!r}"

        page.goto(f"{base_url}/workspace/sign-in")
        page.fill("#username", username)
        page.fill("#password", password)
        page.click("button[type=submit]")
        page.wait_for_url("**/workspace")

        page.click("a[href='/workspace/account/password']")
        page.wait_for_url("**/workspace/account/password")
        page.fill("#current_password", password)
        page.fill("#new_password", new_password)
        page.click("form:has(#new_password) button[type=submit]")
        status = page.locator("[role=status]").inner_text().strip()
        assert status == "Password updated.", f"unexpected password status: {status!r}"
        browser.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    parser.add_argument("--new-password", default="rotated-pass-1")
    parser.add_argument("--break-expected", action="store_true")
    args = parser.parse_args()
    run_replay(args.base, args.username, args.password, args.new_password, args.break_expected)
