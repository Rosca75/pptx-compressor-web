#!/usr/bin/env bash
# =============================================================================
# engine-check.sh — fail if a verbatim engine file was edited in this repo.
# =============================================================================
#
# Every file listed in scripts/engine-files.txt is a byte-for-byte copy of the
# desktop repo (pptx-compressor) at the SHA recorded in UPSTREAM.md. This
# script recomputes each file's SHA-256 and compares it with the hash block in
# UPSTREAM.md (between the engine-hashes markers). Any difference, missing file
# or unlisted file makes it exit non-zero, which fails CI.
#
# Usage: scripts/engine-check.sh        (run from anywhere inside the repo)
# =============================================================================
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"

# Extract "hash  path" lines between the two markers in UPSTREAM.md.
recorded="$(sed -n '/<!-- engine-hashes:begin -->/,/<!-- engine-hashes:end -->/p' UPSTREAM.md |
  grep -E '^[0-9a-f]{64}  ' || true)"
if [ -z "$recorded" ]; then
  echo "engine-check: no hash block found in UPSTREAM.md" >&2
  exit 1
fi

# The list of files that must be hashed (comments and blank lines removed).
listed="$(grep -vE '^\s*(#|$)' scripts/engine-files.txt | sort)"
hashed="$(printf '%s\n' "$recorded" | awk '{print $2}' | sort)"
if [ "$listed" != "$hashed" ]; then
  echo "engine-check: scripts/engine-files.txt and the UPSTREAM.md hash block list different files" >&2
  diff <(printf '%s\n' "$listed") <(printf '%s\n' "$hashed") >&2 || true
  exit 1
fi

# sha256sum -c re-hashes each file and reports any mismatch.
if printf '%s\n' "$recorded" | sha256sum --quiet -c -; then
  echo "engine-check: all $(printf '%s\n' "$recorded" | wc -l) verbatim files match UPSTREAM.md"
else
  echo "engine-check: a verbatim engine file differs from upstream." >&2
  echo "Fix the bug in pptx-compressor, then port it with scripts/engine-sync.sh." >&2
  exit 1
fi
