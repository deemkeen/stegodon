#!/usr/bin/env bash
# Release stegodon: bump util/version.txt, commit "Release vX.Y.Z", tag it and
# push commit and tag together. The tag starts .github/workflows/release.yml
# (tests, GitHub release, Docker image incl. "latest", announcement).
#
# Usage: scripts/release.sh 1.8.7 [--dry-run]
set -euo pipefail

VERSION="${1:-}"
DRY_RUN="${2:-}"
if [[ ! "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
	echo "usage: $0 X.Y.Z [--dry-run]" >&2
	exit 1
fi
TAG="v$VERSION"

cd "$(git rev-parse --show-toplevel)"

BRANCH="$(git symbolic-ref --short HEAD)"
if [ "$BRANCH" != "main" ]; then
	echo "Releases are made from main (current branch: $BRANCH)" >&2
	exit 1
fi
if [ -n "$(git status --porcelain)" ]; then
	echo "Working tree is not clean" >&2
	exit 1
fi
git fetch --quiet --tags origin main
if [ "$(git rev-parse HEAD)" != "$(git rev-parse origin/main)" ]; then
	echo "main is not in sync with origin/main (pull or push first)" >&2
	exit 1
fi
if git rev-parse -q --verify "refs/tags/$TAG" >/dev/null; then
	echo "Tag $TAG already exists" >&2
	exit 1
fi
CURRENT="$(tr -d '[:space:]' < util/version.txt)"
if [ "$CURRENT" = "$VERSION" ]; then
	echo "util/version.txt is already $VERSION" >&2
	exit 1
fi

# Fail here instead of 10 minutes later in CI
echo "Running checks..."
test -z "$(gofmt -l $(git ls-files '*.go'))" || { echo "gofmt needed" >&2; exit 1; }
go mod tidy -diff
go vet ./...
if ! out="$(go test ./... 2>&1)"; then
	printf '%s\n' "$out" | grep -v '^ok' >&2
	exit 1
fi

PREV="$(git describe --tags --abbrev=0 2>/dev/null || true)"
echo
echo "Releasing $TAG (was $CURRENT). Changes since ${PREV:-the beginning}:"
git log --oneline ${PREV:+"$PREV"..HEAD} | head -30
echo

if [ "$DRY_RUN" = "--dry-run" ]; then
	echo "Dry run: nothing changed"
	exit 0
fi
read -r -p "Commit, tag and push $TAG? [y/N] " answer
[ "$answer" = "y" ] || [ "$answer" = "Y" ] || { echo "Aborted"; exit 1; }

printf '%s\n' "$VERSION" > util/version.txt
git commit --quiet -m "Release $TAG" util/version.txt
git tag -a "$TAG" -m "stegodon $TAG"
# Atomic: either both main and the tag arrive, or neither
git push --atomic origin main "$TAG"

echo
echo "Pushed $TAG. Follow the release: gh run watch \$(gh run list --workflow Release --limit 1 --json databaseId -q '.[0].databaseId')"
