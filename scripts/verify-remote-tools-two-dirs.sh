#!/usr/bin/env bash
# Verify aicli-remote-tools per-call workdir support across two directories.
#
# Layout:
#   <temp>/ws       workspace root (default cwd + relative anchor + jail root)
#   <temp>/shared   extra allowed root (only reachable via absolute path or workdir)
#
# This is a local verification harness. It deliberately starts the server on
# loopback with --allow-all and a fixed test token; do not reuse that
# configuration for a real target.
set -euo pipefail

# Resolve repo root, preferring the Windows-native spelling on Git Bash.
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) ROOT="$(cd "$ROOT" && pwd -W)" ;;
esac

TMP="$ROOT/.tmp/verify-rt-two-dirs-$$"
PORT="${PORT:-18767}"
rm -rf "$TMP"
mkdir -p "$TMP/ws" "$TMP/shared" "$TMP/bin" "$TMP/jobs" "$TMP/artifacts"

printf 'A-original\n' > "$TMP/ws/a.txt"
printf 'B-original\n' > "$TMP/shared/b.txt"
: > "$TMP/empty.yaml"

TOKEN="0123456789abcdef0123456789abcdef0123456789abcdef"
printf '%s\n' "$TOKEN" > "$TMP/token"
chmod 600 "$TMP/token" 2>/dev/null || true

cleanup() {
  if [[ -n "${SERVER_PID:-}" ]]; then
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT

echo "== build =="
(cd "$ROOT/backend" && go build -o "$TMP/bin/aicli-remote-tools.exe" ./cmd/aicli-remote-tools)
(cd "$ROOT/backend" && go build -o "$TMP/bin/probe.exe" ./scripts/remotetools_probe.go)

echo "== start server =="
echo "   workspace   : $TMP/ws"
echo "   allowedRoots: $TMP/shared"
echo "   mcp         : http://127.0.0.1:$PORT/mcp"
"$TMP/bin/aicli-remote-tools.exe" serve \
  --config "$TMP/empty.yaml" --no-auto-init --no-gateway \
  --http --http-listen "127.0.0.1:$PORT" --http-token-file "$TMP/token" \
  --workspace "$TMP/ws" --allowed-roots "$TMP/shared" \
  --profile all --tool-prefix rt --allow-all \
  --jobs-root "$TMP/jobs" --artifacts-root "$TMP/artifacts" \
  --audit "$TMP/audit.ndjson" \
  >"$TMP/server.log" 2>&1 &
SERVER_PID=$!

ready=0
for _ in $(seq 1 100); do
  if curl -s -o /dev/null "http://127.0.0.1:$PORT/mcp" 2>/dev/null; then
    ready=1
    break
  fi
  if ! kill -0 "$SERVER_PID" 2>/dev/null; then
    echo "server exited early:"
    cat "$TMP/server.log"
    exit 1
  fi
  sleep 0.2
done
if [[ "$ready" != 1 ]]; then
  echo "server did not become ready:"
  cat "$TMP/server.log"
  exit 1
fi

probe() {
  "$TMP/bin/probe.exe" -url "http://127.0.0.1:$PORT/mcp" -token "$TOKEN" "$@"
}

fail() {
  echo "FAIL: $*"
  echo "server log: $TMP/server.log"
  exit 1
}

assert_contains() {
  local body="$1" needle="$2" label="$3"
  if ! grep -Fq -- "$needle" <<<"$body"; then
    printf 'body: %s\n' "$body"
    fail "$label (missing '$needle')"
  fi
  echo "PASS: $label"
}

echo "== read: workspace A =="
body="$(probe -tool rt__view -args '{"file_path":"a.txt"}')"
assert_contains "$body" "A-original" "read ws/a.txt via workspace root"

echo "== read: shared B via relative workdir =="
body="$(probe -tool rt__view -args '{"workdir":"../shared","file_path":"b.txt"}')"
assert_contains "$body" "B-original" "read shared/b.txt via workdir=../shared"

echo "== read: shared B via absolute path =="
body="$(probe -tool rt__view -args "{\"file_path\":\"$TMP/shared/b.txt\"}")"
assert_contains "$body" "B-original" "read shared/b.txt via absolute path"

echo "== list: shared B via relative workdir =="
body="$(probe -tool rt__list_dir -args '{"workdir":"../shared","path":""}')"
assert_contains "$body" "b.txt" "list shared/ via workdir=../shared"

echo "== negative: without workdir, relative b.txt must not resolve to B =="
body="$(probe -tool rt__view -args '{"file_path":"b.txt"}' 2>&1 || true)"
if grep -Fq "B-original" <<<"$body"; then
  fail "relative b.txt without workdir unexpectedly read B"
fi
echo "PASS: relative path stays anchored at A"

echo "== write: workspace A =="
probe -tool rt__write -args '{"file_path":"a-new.txt","content":"A-new"}' >/dev/null
[[ -f "$TMP/ws/a-new.txt" ]] || fail "ws/a-new.txt was not created"
grep -qx "A-new" "$TMP/ws/a-new.txt" || fail "ws/a-new.txt content mismatch"
echo "PASS: wrote ws/a-new.txt"

echo "== write: shared B via workdir =="
probe -tool rt__write -args '{"workdir":"../shared","file_path":"b-new.txt","content":"B-new"}' >/dev/null
[[ -f "$TMP/shared/b-new.txt" ]] || fail "shared/b-new.txt was not created"
grep -qx "B-new" "$TMP/shared/b-new.txt" || fail "shared/b-new.txt content mismatch"
[[ ! -e "$TMP/ws/b-new.txt" ]] || fail "write leaked into workspace A"
echo "PASS: wrote shared/b-new.txt"

echo "== append + edit: shared B via workdir =="
probe -tool rt__append_write -args '{"workdir":"../shared","file_path":"b-new.txt","content":"-more\n"}' >/dev/null
probe -tool rt__edit -args '{"workdir":"../shared","file_path":"b-new.txt","old_string":"B-new","new_string":"B-edited"}' >/dev/null
grep -q "B-edited" "$TMP/shared/b-new.txt" || fail "edit did not apply in B"
grep -q -- "-more" "$TMP/shared/b-new.txt" || fail "append did not apply in B"
echo "PASS: append+edit landed in shared/b-new.txt"

echo "== non-sticky: next write without workdir must return to A =="
probe -tool rt__write -args '{"file_path":"sticky.txt","content":"root"}' >/dev/null
[[ -f "$TMP/ws/sticky.txt" ]] || fail "ws/sticky.txt was not created"
[[ ! -e "$TMP/shared/sticky.txt" ]] || fail "workdir leaked into the next call"
echo "PASS: workdir is not sticky"

echo "== shell: workdir and default cwd =="
probe -tool rt__shell -args '{"command":"pwd > where.txt","workdir":"../shared"}' >/dev/null
[[ -f "$TMP/shared/where.txt" ]] || fail "shell did not run in shared/"
grep -q "shared" "$TMP/shared/where.txt" || fail "shell pwd mismatch in shared/"
probe -tool rt__shell -args '{"command":"pwd > where-root.txt"}' >/dev/null
[[ -f "$TMP/ws/where-root.txt" ]] || fail "shell did not return to ws/"
[[ ! -e "$TMP/shared/where-root.txt" ]] || fail "shell cwd stuck in shared/"
echo "PASS: shell workdir works and is not sticky"

echo "== negative: file as workdir / escaping workdir =="
body="$(probe -tool rt__view -args '{"workdir":"../shared/b.txt","file_path":"b.txt"}' 2>&1 || true)"
assert_contains "$body" "not a directory" "file workdir rejected"
body="$(probe -tool rt__view -args '{"workdir":"../../..","file_path":"x.txt"}' 2>&1 || true)"
assert_contains "$body" "PATH_DENIED" "workdir outside allowed roots rejected"

echo "== audit: workdir is recorded =="
[[ -f "$TMP/audit.ndjson" ]] || fail "audit log was not created"
grep -Fq '"workdir":"../shared"' "$TMP/audit.ndjson" || fail "audit record does not contain workdir"
echo "PASS: audit contains the per-call workdir"

echo "== files =="
find "$TMP/ws" "$TMP/shared" -maxdepth 1 -type f -print | sort

echo
echo "ALL PASS"
echo "temp      : $TMP"
echo "server log: $TMP/server.log"
echo "audit log : $TMP/audit.ndjson"
