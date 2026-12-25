#!/usr/bin/env bash
# Resolve the exact source and channel before any package write permissions are granted.
set -euo pipefail

stable_pattern='(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
repo="$GITHUB_REPOSITORY"
source="$(git rev-parse HEAD)"
channel=nightly
run_number="${GITHUB_RUN_NUMBER:-}"

case "$GITHUB_REF" in
  refs/tags/*)
    tag="${GITHUB_REF#refs/tags/}"
    [[ "$tag" =~ ^${stable_pattern}$ ]]
    git merge-base --is-ancestor "$source" refs/remotes/origin/main
    object=$(gh api "repos/$repo/git/ref/tags/$tag" --jq '.object | select(.type == "tag") | .sha')
    test -n "$object"
    gh api "repos/$repo/git/tags/$object" | jq -e --arg sha "$source" '.verification.verified and .object.type == "commit" and .object.sha == $sha' >/dev/null
    channel=stable
    ;;
  refs/heads/codex/*)
    channel=dev
    candidate="${GITHUB_REF#refs/heads/codex/}"
    [[ "$candidate" =~ ^${stable_pattern}$ ]] || exit 0
    ;;
  refs/heads/main)
    # A scheduled check catches bot merges whose GitHub token suppresses push workflows.
    if [[ "$GITHUB_EVENT_NAME" == schedule ]]; then
      source=$(gh api "repos/$repo/pulls?state=closed&base=main&sort=updated&direction=desc&per_page=50" \
        --jq '[.[] | select(.user.login == "dependabot[bot]" and .merged_at != null)] | sort_by(.merged_at) | last | .merge_commit_sha // ""')
      [[ "$source" =~ ^[a-f0-9]{40}$ ]] || exit 0
    else
      pr=$(gh api "repos/$repo/commits/$source/pulls" --jq '[.[] | select(.user.login == "dependabot[bot]" and .merged_at != null and .base.ref == "main")] | first | .number // ""')
      test -n "$pr" || exit 0
    fi
    git merge-base --is-ancestor "$source" refs/remotes/origin/main
    stable=$(gh release view --repo "$repo" --json tagName --jq .tagName)
    [[ "${stable#v}" =~ ^${stable_pattern}$ ]]
    candidate="${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.$((BASH_REMATCH[3] + 1))"
    if git merge-base --is-ancestor "$source" "$stable"; then
      exit 0
    fi
    ;;
  *) exit 0 ;;
esac

if [[ "$channel" != stable ]]; then
  [[ "$run_number" =~ ^[1-9][0-9]*$ ]]
  tag="${candidate}-${channel}.${run_number}"
  # A dependency merge may be discovered by both the push and the scheduled poll.
  while IFS= read -r existing; do
    if [[ "$existing" == "$candidate-$channel."* && "$existing" != "$tag" ]] \
      && gh release view "$existing" --repo "$repo" --json isDraft --jq '.isDraft' 2>/dev/null | grep -qx false; then
      exit 0
    fi
  done < <(git tag --points-at "$source")
fi

published=false
if gh release view "$tag" --repo "$repo" --json isDraft --jq '.isDraft' 2>/dev/null | grep -qx false; then
  # Only an explicit retry of promotion should move a channel for a published build.
  [[ "$channel" == stable || "${GITHUB_RUN_ATTEMPT:-1}" != 1 ]] || exit 0
  published=true
fi
printf 'tag=%s\nversion=%s\nsource=%s\nchannel=%s\npublished=%s\n' "$tag" "$tag" "$source" "$channel" "$published" >>"$GITHUB_OUTPUT"
