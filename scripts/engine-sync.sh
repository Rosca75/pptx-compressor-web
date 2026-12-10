#!/usr/bin/env bash
# =============================================================================
# engine-sync.sh — port upstream engine changes into this repo.
# =============================================================================
#
# Usage: scripts/engine-sync.sh <path-to-pptx-compressor-checkout> [new-sha]
#
#   new-sha defaults to the upstream checkout's origin/main.
#
# What it does (the upstream checkout is only READ, never modified):
#   1. Reads the recorded upstream SHA from UPSTREAM.md.
#   2. Runs `git -C <upstream> diff <recorded> <new> -- <verbatim files>` and
#      applies that patch here with `git apply` (fails cleanly on conflict).
#   3. Rewrites the SHA line and the hash block in UPSTREAM.md.
#   4. Lists upstream changes this script does NOT port automatically:
#      app.go / main.go (hand-ported into analysis.go / session.go / handlers.go),
#      static/ (copied then adapted), go.mod, and new upstream .go files.
#
# Afterwards: go vet ./... && gofmt -l . && go test ./... && scripts/engine-check.sh
# =============================================================================
set -euo pipefail

if [ $# -lt 1 ]; then
  echo "usage: $0 <upstream-checkout> [new-sha]" >&2
  exit 2
fi
upstream="$1"
root="$(git rev-parse --show-toplevel)"
cd "$root"

old="$(sed -n 's/^Upstream SHA: `\([0-9a-f]\{40\}\)`.*/\1/p' UPSTREAM.md | head -1)"
if [ -z "$old" ]; then
  echo "engine-sync: could not read 'Upstream SHA:' from UPSTREAM.md" >&2
  exit 1
fi
new="$(git -C "$upstream" rev-parse "${2:-origin/main}")"
if [ "$old" = "$new" ]; then
  echo "engine-sync: already at $new"
  exit 0
fi

mapfile -t files < <(grep -vE '^\s*(#|$)' scripts/engine-files.txt)

echo "engine-sync: $old -> $new"
patch="$(mktemp)"
trap 'rm -f "$patch"' EXIT
git -C "$upstream" diff --binary "$old" "$new" -- "${files[@]}" > "$patch"
if [ -s "$patch" ]; then
  git apply --whitespace=nowarn "$patch"
  echo "engine-sync: applied changes to:"
  git -C "$upstream" diff --stat "$old" "$new" -- "${files[@]}"
else
  echo "engine-sync: no verbatim engine file changed upstream"
fi

# Rewrite the recorded SHA and the hash block in UPSTREAM.md.
hashes="$(sha256sum "${files[@]}")"
awk -v sha="$new" -v hashes="$hashes" '
  /^Upstream SHA: `/ { print "Upstream SHA: `" sha "`"; next }
  /<!-- engine-hashes:begin -->/ { print; print "```text"; print hashes; print "```"; skip=1; next }
  /<!-- engine-hashes:end -->/ { skip=0 }
  !skip { print }
' UPSTREAM.md > UPSTREAM.md.tmp && mv UPSTREAM.md.tmp UPSTREAM.md

echo
echo "engine-sync: upstream changes that need a hand port (review each):"
git -C "$upstream" diff --stat "$old" "$new" -- app.go main.go go.mod static/ || true
echo
echo "engine-sync: new upstream Go files (add to scripts/engine-files.txt if engine):"
git -C "$upstream" diff --name-only --diff-filter=A "$old" "$new" -- '*.go' || true
echo
echo "Next: go vet ./... && gofmt -l . && go test ./... && scripts/engine-check.sh"
