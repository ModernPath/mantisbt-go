#!/usr/bin/env bash
set -euo pipefail

if [[ $# -gt 1 || ( $# -eq 1 && "$1" != "--demo" ) ]]; then
  printf '%s\n' 'Usage: tests/run.sh [--demo]' >&2
  exit 2
fi

target_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$target_dir"

database_container=''
cleanup() {
  if [[ -n "$database_container" ]]; then
    docker stop "$database_container" >/dev/null
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

database_container="$(docker run --rm --detach \
  --env POSTGRES_HOST_AUTH_METHOD=trust \
  --publish 127.0.0.1::5432 postgres:16-alpine)"
database_address="$(docker port "$database_container" 5432/tcp)"
if [[ ! "$database_address" =~ ^127\.0\.0\.1:[0-9]+$ ]]; then
  printf '%s\n' 'Expected a loopback PostgreSQL port.' >&2
  exit 1
fi
export MANTIS_PILOT_PG_DSN="postgresql://postgres@$database_address/postgres?sslmode=disable"
export PYTHONDONTWRITEBYTECODE=1

for ((attempt = 0; attempt < 30; attempt++)); do
  if pg_isready --quiet --timeout=1 --dbname="$MANTIS_PILOT_PG_DSN"; then
    break
  fi
  sleep 1
done
if ! pg_isready --quiet --timeout=1 --dbname="$MANTIS_PILOT_PG_DSN"; then
  printf '%s\n' 'The disposable PostgreSQL fixture did not start.' >&2
  exit 1
fi

if [[ "${1:-}" == "--demo" ]]; then
  python3 tests/browser/demo.py
  exit
fi

go test -race -count=1 -timeout=20m ./...
go vet ./...
python3 tests/browser/root_entry.py
python3 tests/browser/projects.py
MANTIS_PILOT_QUEUE_FILTER_INTEGRATED=1 python3 tests/browser/workspace_queue.py
python3 tests/browser/workspace_compatibility.py
python3 tests/browser/api_tokens.py
python3 tests/browser/api_tokens_replay.py
for token_case in unused-label revoke-status owner-only; do
  python3 tests/browser/api_tokens_break.py "$token_case"
done
python3 tests/browser/note_journey.py
python3 tests/browser/note_replay.py
python3 tests/browser/note_replay.py --break-expectation acting-editor
python3 tests/browser/note_replay.py --case visibility
python3 tests/browser/note_replay.py --case visibility --break-expectation private-peer-access
python3 tests/browser/note_replay.py --case delete
python3 tests/browser/note_replay.py --case delete --break-expectation deleted-note-exists
python3 tests/parity/attachment_download.py
python3 tests/parity/attachment_download.py --break-expectation private-note-visibility
python3 tests/browser/attachment_journey.py inspector-download
python3 tests/parity/attachment_upload.py
python3 tests/parity/attachment_upload.py --break-expectation atomic-batch-refusal
python3 tests/browser/attachment_journey.py configured-picker
python3 tests/browser/attachment_journey.py remove
python3 tests/browser/attachment_journey.py remove --break-expectation sibling-preservation
python3 tests/browser/attachment_journey.py forms
python3 tests/browser/attachment_journey.py forms --break-expectation ordinary-picker-attachment
python3 tests/browser/issue_assignment_replay.py
python3 tests/browser/issue_assignment_replay.py --break-expectation visible-handler
python3 tests/browser/issue_assignment_replay.py --split-threshold
python3 tests/browser/issue_edit_replay.py --case b1
python3 tests/browser/issue_edit_replay.py --case b2
python3 tests/browser/issue_edit_replay.py --break-expectation visible-summary
python3 tests/browser/issue_edit_replay.py --break-expectation stale-state
python3 tests/browser/issue_status_journey.py
python3 tests/browser/issue_relationship_journey.py

python3 tests/browser/report_replay.py
python3 tests/browser/report_replay.py --break-expectation summary
python3 tests/browser/report_replay.py --case readback
python3 tests/browser/report_replay.py --case readback --break-expectation visibility

for queue_case in ordinary-ur ordinary-sr; do
  python3 tests/browser/workspace_queue_replay.py "$queue_case"
  python3 tests/browser/workspace_queue_break.py "$queue_case"
done

for queue_case in presentation advanced; do
  python3 tests/browser/workspace_compat_replay.py "$queue_case"
  python3 tests/browser/workspace_compat_break.py "$queue_case"
done

python3 tests/browser/sprint2_chrome.py
python3 tests/browser/sprint2_all_chrome.py
