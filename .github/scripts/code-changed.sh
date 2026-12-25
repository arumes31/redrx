#!/usr/bin/env bash
# Prints code=false when only documentation changed since a state whose checks
# have passed, otherwise code=true. Any doubt or failure means code=true.
set -euo pipefail

base=
if [ "$GITHUB_EVENT_NAME" = pull_request ]; then
  base='HEAD^1'
elif [ "$GITHUB_REF" = refs/heads/main ] && [ -n "${BEFORE:-}" ] &&
  docker manifest inspect "ghcr.io/${GITHUB_REPOSITORY,,}:sha-$BEFORE" >/dev/null 2>&1 &&
  git fetch --quiet --depth=1 origin "$BEFORE"; then
  # The commit before this push is published, so it passed. Without that image its
  # run failed or was replaced by this one, and its code still needs the checks.
  base=$BEFORE
fi

code=true
# The same paths as paths-ignore in codeql.yml.
if [ -n "$base" ] && files="$(git diff --name-only --no-renames "$base" HEAD)" &&
  ! grep -qvE '(\.md$|^docs/|^LICENSE$|^\.github/ISSUE_TEMPLATE/)' <<<"$files"; then
  code=false
fi
echo "code=$code"
