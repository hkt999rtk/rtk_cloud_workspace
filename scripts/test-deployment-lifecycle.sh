#!/usr/bin/env bash
set -euo pipefail
umask 077

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ $# != 2 || "$1" != --fixtures ]]; then
  echo "Usage: $0 --fixtures /absolute/path/to/native-fixtures" >&2
  echo "Requires image-manifest.json, a clean Video Cloud source/ checkout, and digest-named public registry responses in oci/." >&2
  exit 2
fi
FIXTURES="$2"
[[ "$FIXTURES" = /* && -f "$FIXTURES/image-manifest.json" && -d "$FIXTURES/source/.git" && -d "$FIXTURES/oci" ]] || { echo "FAIL: incomplete native fixtures" >&2; exit 2; }
[[ "$(uname -s)" = Darwin && -x /usr/bin/sandbox-exec ]] || { echo "FAIL: the native script fixture requires macOS network isolation" >&2; exit 2; }
LIFECYCLE_TMP="$(cd "${TMPDIR:-/tmp}" && pwd -P)"
LIFECYCLE_FIXTURES="$(cd "$FIXTURES" && pwd -P)"
case "$LIFECYCLE_FIXTURES/" in
  "$LIFECYCLE_TMP/"*) ;;
  *) echo "FAIL: fixtures must be inside TMPDIR ($LIFECYCLE_TMP); select their temporary root before running." >&2; exit 2 ;;
esac
docker info >/dev/null
EVIDENCE="$(mktemp -d "${TMPDIR:-/tmp}/rtk-deployment-lifecycle.XXXXXX")"
echo "Running official preflight -> create -> controlled interruption -> preflight -> resume -> health."
echo "Evidence: $EVIDENCE/events.jsonl"
cd "$ROOT/scripts/go"
status=0
RTK_TEST_LIFECYCLE_COMPLETE=1 \
RTK_TEST_FRESH_SHELL=1 RTK_TEST_FRESH_CREATE=1 RTK_TEST_OPENBAO_FIRST=1 \
RTK_TEST_REAL_REGISTRAR=1 RTK_TEST_FOUNDATION_JOBS=1 \
RTK_TEST_STOP_BEFORE_CUSTODY=1 RTK_TEST_OPENBAO_FIRST_PROOF=0 \
RTK_TEST_VIDEO_RELEASE_MANIFEST="$FIXTURES/image-manifest.json" \
RTK_TEST_RELEASE_SOURCE="$FIXTURES/source" \
RTK_TEST_FOUNDATION_OCI_INPUT_DIR="$FIXTURES/oci" \
RTK_TEST_OPENBAO_OCI_INPUT_DIR="$FIXTURES/oci" \
GOWORK=off GOPROXY=off \
go test ./rtk-cloud -run '^TestIsolatedFreshShellPreflightReportsRealNoGo$' -count=1 -timeout=45m -json >"$EVIDENCE/events.jsonl" 2>&1 || status=$?
if [[ $status -ne 0 ]]; then
  tail -n 20 "$EVIDENCE/events.jsonl"
  echo "FAIL: complete script lifecycle; preserved evidence: $EVIDENCE" >&2
  exit "$status"
fi
echo "PASS: complete isolated official-script lifecycle; evidence: $EVIDENCE"
