"""Comparator break check for UR-314-0 (Account recovery and password/email updates)."""

import argparse
from account_recovery_replay import run_replay

# TestCase: 9953a3b2-6612-42e3-bab8-e5785a61eb48

if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", required=True)
    parser.add_argument("--username", required=True)
    parser.add_argument("--password", required=True)
    args = parser.parse_args()
    run_replay(args.base, args.username, args.password, "rotated-pass-1", break_expected=True)
