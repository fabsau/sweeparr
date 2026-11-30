#!/usr/bin/env bash
# Resolve the exact source and channel before any package write permissions are granted.
set -euo pipefail

stable_pattern='v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
repo="$GITHUB_REPOSITORY"
source="$(git rev-parse HEAD)"
channel=nightly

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
    candidate="v${GITHUB_REF#refs/heads/codex/}"
    [[ "$candidate" =~ ^${stable_pattern}$ ]] || exit 0
    tag="$candidate-nightly.g$source"
    ;;
  refs/heads/main)
    # A scheduled check catches bot merges whose GitHub token suppresses push workflows.
    if [[ "$GITHUB_EVENT_NAME" == schedule ]]; then
      source=$(gh api "repos/$repo/pulls?state=closed&base=main&sort=updated&direction=desc&per_page=50" \
        --jq '[.[] | select(.user.login == "dependabot[bot]" and .merged_at != null)] | sort_by(.merged_at) | last | .merge_commit_sha // ""')
      [[ "$source" =~ ^[a-f0-9]{40}$ ]] || exit 0
    elif [[ "$GITHUB_EVENT_NAME" == push ]]; then
      pr=$(gh api "repos/$repo/commits/$source/pulls" --jq '[.[] | select(.user.login == "dependabot[bot]" and .merged_at != null and .base.ref == "main")] | first | .number // ""')
      test -n "$pr" || exit 0
    fi
    git merge-base --is-ancestor "$source" refs/remotes/origin/main
    stable=$(gh release view --repo "$repo" --json tagName --jq .tagName)
    [[ "$stable" =~ ^${stable_pattern}$ ]]
    if git merge-base --is-ancestor "$source" "$stable"; then
      exit 0
    fi
    tag="v${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.$((BASH_REMATCH[3] + 1))-nightly.g$source"
    ;;
  *) exit 0 ;;
esac

published=false
if gh release view "$tag" --repo "$repo" --json isDraft --jq '.isDraft' 2>/dev/null | grep -qx false; then
  # Only an explicit retry of promotion should move a channel for a published build.
  [[ "$channel" == stable || "${GITHUB_RUN_ATTEMPT:-1}" != 1 ]] || exit 0
  published=true
fi
printf 'tag=%s\nversion=%s\nsource=%s\nchannel=%s\npublished=%s\n' "$tag" "${tag#v}" "$source" "$channel" "$published" >> "$GITHUB_OUTPUT"
