#!/usr/bin/env bash
# Writes the release notes for a version tag to stdout: the commit subjects
# since the previous version tag, one bullet each.
#
#   tools/release-notes.sh vX.Y.Z
#
# Needs the full history and the tags. Subjects are only ever printed.
set -euo pipefail

tag_re='^v[0-9]+\.[0-9]+\.[0-9]+$'
tag="${1:-}"
if ! printf '%s\n' "$tag" | grep -Eq "$tag_re"; then
  echo "release-notes: '$tag' is not a vX.Y.Z tag" >&2
  exit 1
fi
if ! git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
  echo "release-notes: tag '$tag' does not exist" >&2
  exit 1
fi

prev="$(git tag --merged "$tag" --list 'v[0-9]*' --sort=-v:refname | grep -E "$tag_re" |
  awk -v t="$tag" 'on { print; exit } $0 == t { on = 1 }')"

if [ -z "$prev" ]; then
  echo "The first release from this repository."
  exit 0
fi

lines="$(git log --no-merges --format='- %s' "$prev..$tag")"
if [ -n "$lines" ]; then
  printf '## Changes\n\n%s\n' "$lines"
else
  echo "No changes since ${prev}."
fi
