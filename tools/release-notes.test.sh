#!/usr/bin/env bash
# Checks tools/release-notes.sh against a throwaway repository.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
cd "$work"
git init -q
git config user.email test@example.invalid
git config user.name test

commit() { echo "$1" >> f.txt; git add f.txt; git commit -q -m "$1"; }
fail() { echo "FAIL: $1" >&2; exit 1; }

commit "Start"
git tag v0.1.0
out="$(bash "$here/release-notes.sh" v0.1.0)"
[ "$out" = "The first release from this repository." ] || fail "first release: $out"

commit "Fix the tray"
commit "Add a setting"
git tag v0.1.1
out="$(bash "$here/release-notes.sh" v0.1.1)"
printf '%s\n' "$out" | grep -qx -- '- Fix the tray' || fail "missing subject: $out"
printf '%s\n' "$out" | grep -qx -- '- Add a setting' || fail "missing subject: $out"
printf '%s\n' "$out" | grep -q 'Start' && fail "older subject listed: $out"

git tag v0.1.2
out="$(bash "$here/release-notes.sh" v0.1.2)"
[ "$out" = "No changes since v0.1.1." ] || fail "no changes: $out"

if bash "$here/release-notes.sh" 0.1.2 2>/dev/null; then fail "a tag without v was accepted"; fi
if bash "$here/release-notes.sh" v9.9.9 2>/dev/null; then fail "a missing tag was accepted"; fi

echo "release-notes: ok"
