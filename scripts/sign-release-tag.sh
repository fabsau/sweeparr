#!/usr/bin/env bash
# Sign a prerelease tag only after the selected source passed verification.
set -euo pipefail
: "${RELEASE_TAG:?}" "${RELEASE_SOURCE:?}"
[[ "$RELEASE_TAG" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)-(dev|nightly)\.[1-9][0-9]*$ ]]
[[ "$RELEASE_SOURCE" =~ ^[a-f0-9]{40}$ ]]
if git show-ref --verify --quiet "refs/tags/$RELEASE_TAG"; then
  [[ "$(git cat-file -t "$RELEASE_TAG")" == tag ]]
  if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" == 1 ]]; then git verify-tag "$RELEASE_TAG"; fi
  [[ "$(git rev-parse "$RELEASE_TAG^{commit}")" == "$RELEASE_SOURCE" ]]
else
  : "${RELEASE_SIGNING_KEY:?Configure the repository RELEASE_SIGNING_KEY secret}"
  : "${RELEASE_SIGNING_EMAIL:?Configure the matching RELEASE_SIGNING_EMAIL repository variable}"
  export GNUPGHOME
  GNUPGHOME=$(mktemp -d)
  chmod 700 "$GNUPGHOME"
  cleanup() { gpgconf --homedir "$GNUPGHOME" --kill gpg-agent || true; rm -rf "$GNUPGHOME"; }
  trap cleanup EXIT
  printf '%s' "$RELEASE_SIGNING_KEY" | gpg --batch --import
  unset RELEASE_SIGNING_KEY
  fingerprint=$(gpg --batch --with-colons --list-secret-keys | awk -F: '$1 == "fpr" { print $10; exit }')
  [[ "$fingerprint" =~ ^[A-F0-9]{40,64}$ ]]
  export RELEASE_PASSPHRASE_FILE="$GNUPGHOME/passphrase"
  (umask 077; printf '%s' "${RELEASE_SIGNING_PASSPHRASE:-}" > "$RELEASE_PASSPHRASE_FILE")
  unset RELEASE_SIGNING_PASSPHRASE
  wrapper="$GNUPGHOME/sign"
  cat > "$wrapper" <<'GPG'
#!/usr/bin/env bash
exec gpg --batch --pinentry-mode loopback --passphrase-file "$RELEASE_PASSPHRASE_FILE" "$@"
GPG
  chmod 700 "$wrapper"
  git -c user.name='Sweeparr Releases' -c user.email="$RELEASE_SIGNING_EMAIL" \
    -c gpg.program="$wrapper" -c user.signingkey="$fingerprint" \
    tag -s "$RELEASE_TAG" "$RELEASE_SOURCE" -m "Sweeparr $RELEASE_TAG"
  git verify-tag "$RELEASE_TAG"
fi
if [[ "${RELEASE_TAG_LOCAL_ONLY:-0}" != 1 ]]; then
  git -c credential.helper= -c credential.helper='!gh auth git-credential' \
    push "https://github.com/$GITHUB_REPOSITORY.git" "refs/tags/$RELEASE_TAG"
  object=$(git rev-parse "$RELEASE_TAG^{tag}")
  gh api "repos/$GITHUB_REPOSITORY/git/tags/$object" --jq '.verification.verified' | grep -qx true
fi
