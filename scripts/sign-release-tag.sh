#!/usr/bin/env bash
# Sign or create a prerelease tag only after the selected source passed verification.
set -euo pipefail
: "${RELEASE_TAG:?}" "${RELEASE_SOURCE:?}"
[[ "$RELEASE_TAG" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-(dev|nightly)\.[1-9][0-9]*$ ]]
[[ "$RELEASE_SOURCE" =~ ^[a-f0-9]{40}$ ]]

if git show-ref --verify --quiet "refs/tags/$RELEASE_TAG"; then
  [[ "$(git cat-file -t "$RELEASE_TAG")" == tag ]]
  if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" == 1 ]]; then git verify-tag "$RELEASE_TAG"; fi
  [[ "$(git rev-parse "$RELEASE_TAG^{commit}")" == "$RELEASE_SOURCE" ]]
  if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" != 1 ]]; then
    git -c credential.helper= -c credential.helper='!gh auth git-credential' \
      push "https://github.com/$GITHUB_REPOSITORY.git" "refs/tags/$RELEASE_TAG"
  fi
  exit 0
fi

if [[ -n "${RELEASE_SIGNING_KEY:-}" && -n "${RELEASE_SIGNING_EMAIL:-}" ]]; then
  export GNUPGHOME
  GNUPGHOME=$(mktemp -d)
  chmod 700 "$GNUPGHOME"
  # shellcheck disable=SC2329
  cleanup() {
    gpgconf --homedir "$GNUPGHOME" --kill gpg-agent || true
    rm -rf "$GNUPGHOME"
  }
  trap cleanup EXIT
  printf '%s' "$RELEASE_SIGNING_KEY" | gpg --batch --import
  unset RELEASE_SIGNING_KEY
  fingerprint=$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1 == "fpr" { print $10; exit }')
  [[ "$fingerprint" =~ ^[A-F0-9]{40,64}$ ]]
  export RELEASE_PASSPHRASE_FILE="$GNUPGHOME/passphrase"
  (
    umask 077
    printf '%s' "${RELEASE_SIGNING_PASSPHRASE:-}" >"$RELEASE_PASSPHRASE_FILE"
  )
  unset RELEASE_SIGNING_PASSPHRASE
  wrapper="$GNUPGHOME/sign"
  cat >"$wrapper" <<'GPG'
#!/usr/bin/env bash
exec gpg --batch --pinentry-mode loopback --passphrase-file "$RELEASE_PASSPHRASE_FILE" "$@"
GPG
  chmod 700 "$wrapper"
  git -c user.name='Sweeparr Releases' -c user.email="$RELEASE_SIGNING_EMAIL" \
    -c gpg.program="$wrapper" -c user.signingkey="$fingerprint" \
    tag -s "$RELEASE_TAG" "$RELEASE_SOURCE" -m "Sweeparr $RELEASE_TAG"
  git verify-tag "$RELEASE_TAG"
  if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" != 1 ]]; then
    git -c credential.helper= -c credential.helper='!gh auth git-credential' \
      push "https://github.com/$GITHUB_REPOSITORY.git" "refs/tags/$RELEASE_TAG"
    object=$(git rev-parse "$RELEASE_TAG^{tag}")
    gh api "repos/$GITHUB_REPOSITORY/git/tags/$object" --jq '.verification.verified' | grep -qx true
  fi
  exit 0
fi

# When RELEASE_SIGNING_KEY is not configured, create an annotated prerelease tag
# via the GitHub API so automated dev/nightly builds succeed cleanly.
# Stable releases always require a locally GPG/YubiKey-signed tag.
if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" == 1 ]]; then
  echo "RELEASE_SIGNING_KEY and RELEASE_SIGNING_EMAIL are required for local tag signing" >&2
  exit 1
fi
echo "RELEASE_SIGNING_KEY not configured; creating annotated prerelease tag $RELEASE_TAG via GitHub API"
tag_sha=$(gh api "repos/$GITHUB_REPOSITORY/git/tags" \
  -f tag="$RELEASE_TAG" \
  -f message="Sweeparr $RELEASE_TAG" \
  -f object="$RELEASE_SOURCE" \
  -f type="commit" \
  --jq '.sha')
[[ "$tag_sha" =~ ^[a-f0-9]{40}$ ]]
gh api "repos/$GITHUB_REPOSITORY/git/refs" \
  -f ref="refs/tags/$RELEASE_TAG" \
  -f sha="$tag_sha" >/dev/null
