"""Comparator break check for UR-315-0 (Self-service account preferences)."""

import argparse
from account_preferences_replay import run_replay

# TestCase: cece2bd3-1e16-40a2-8d6a-020f3b5c7000

if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    args = parser.parse_args()
    run_replay(args.base, args.username, args.password, break_expected=True)
