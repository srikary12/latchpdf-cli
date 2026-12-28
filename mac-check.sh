#!/bin/bash
# Tests the current commit on this Mac and marks it on GitHub as "Tested on a Mac", which main requires.
# GitHub's own Macs are often unavailable for a long time.
#
# This runs the commit's code on your computer. For someone else's pull request, read all of it first.
set -euo pipefail
cd "$(dirname "$0")"
repo=srikary12/latchpdf-cli
mark="Tested on a Mac"

[[ "$(uname)" == Darwin ]] || { echo "This has to run on a Mac."; exit 1; }
[[ -z "$(git status --porcelain)" ]] || { echo "Commit your changes first, so what's tested is what's marked."; exit 1; }
commit="$(git rev-parse HEAD)"
gh api "repos/$repo/commits/$commit" --silent 2>/dev/null || { echo "Push this commit to GitHub first."; exit 1; }

# A fresh copy, so nothing left lying around in this folder can affect the result.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
git archive "$commit" | tar -x -C "$work"

check() (
  set -e
  cd "$work"
  test -z "$(gofmt -l .)" || { echo "Some files need gofmt."; exit 1; }
  go vet ./...
  go mod verify
  go test -count=1 ./...
  go build -o latchpdf ./cmd/latchpdf
  ./latchpdf merge internal/tool/testdata/rich.pdf internal/tool/testdata/turn90.pdf -o joined.pdf
  ./latchpdf info joined.pdf
)

# Not "if check", because that would switch off "set -e" inside it.
set +e
check
result=$?
set -e
state=success
[[ $result == 0 ]] || state=failure
about="macOS $(sw_vers -productVersion), $(uname -m), $(cd "$work" && go env GOVERSION)"
gh api "repos/$repo/statuses/$commit" -f state="$state" -f context="$mark" -f description="$about" --silent
echo "Marked ${commit:0:7} as $state: $about"
exit $result
