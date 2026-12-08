"""Replay check for UR-315-0 (Self-service account preferences)."""

import argparse
import os
from playwright.sync_api import sync_playwright

# TestCase: d99b9570-8ad1-4a73-9e63-fae371fcbf0f


def run_replay(base_url: str, username: str, password: str, break_expected: bool = False) -> None:
    channel = os.environ.get("MANTIS_PILOT_BROWSER_CHANNEL") or None
    with sync_playwright() as p:
        browser = p.chromium.launch(channel=channel)
        context = browser.new_context(ignore_https_errors=True)
        page = context.new_page()

        page.goto(f"{base_url}/workspace/sign-in")
        page.fill("#username", username)
        page.fill("#password", password)
        page.click("button[type=submit]")
        page.wait_for_url("**/workspace")

        page.click("a[href='/workspace/account/preferences']")
        page.wait_for_url("**/workspace/account/preferences")
        assert page.locator("#redirect_delay").input_value() == "2"

        page.select_option("#timezone", "Europe/Helsinki")
        page.select_option("#language", "finnish")
        page.fill("#redirect_delay", "10")
        page.click("form:has(#redirect_delay) button[type=submit]")
        expected_delay = "99" if break_expected else "10"
        actual_delay = page.locator("#redirect_delay").input_value()
        assert actual_delay == expected_delay, f"delay mismatch: actual={actual_delay} expected={expected_delay}"

        page.click("button:has-text('Reset to defaults')")
        assert page.locator("#redirect_delay").input_value() == "2"
        assert page.locator("#timezone").input_value() == "UTC"
        assert page.locator("#language").input_value() == "english"
        browser.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    parser.add_argument("--break-expected", action="store_true")
    args = parser.parse_args()
    run_replay(args.base, args.username, args.password, args.break_expected)
