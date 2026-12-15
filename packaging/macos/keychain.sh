#!/usr/bin/env bash
# CI: import the Developer ID certificates into a throwaway keychain and
# export the identities for package.sh.
#
# Env: MACOS_SIGN_P12 (base64 .p12 with the "Developer ID Application" and
# "Developer ID Installer" certificates and keys), MACOS_SIGN_P12_PASSWORD.
# Writes MACOS_KEYCHAIN, MACOS_SIGN_IDENTITY and MACOS_INSTALLER_IDENTITY
# (SHA-1 hashes, so no name lands in the log) to $GITHUB_ENV.
set -euo pipefail

if [ -z "${MACOS_SIGN_P12:-}" ]; then
  echo "::warning::MACOS_SIGN_P12 is not set: the Mac binaries are ad-hoc signed and not notarized, and no .pkg is built"
  exit 0
fi
: "${MACOS_SIGN_P12_PASSWORD:?MACOS_SIGN_P12_PASSWORD is not set}"
: "${RUNNER_TEMP:?run in GitHub Actions}"

umask 077
kc="$RUNNER_TEMP/sax-signing.keychain-db"
kcpass=$(openssl rand -hex 24)
p12="$RUNNER_TEMP/sax-signing.p12"
trap 'rm -f "$p12"' EXIT
printf '%s' "$MACOS_SIGN_P12" | base64 --decode > "$p12"

security create-keychain -p "$kcpass" "$kc"
echo "MACOS_KEYCHAIN=$kc" >> "$GITHUB_ENV" # now: the cleanup step deletes it even if the rest fails
security set-keychain-settings -lut 21600 "$kc"
security unlock-keychain -p "$kcpass" "$kc"
security import "$p12" -k "$kc" -P "$MACOS_SIGN_P12_PASSWORD" -T /usr/bin/codesign -T /usr/bin/productbuild -T /usr/bin/pkgbuild
security set-key-partition-list -S apple-tool:,apple: -s -k "$kcpass" "$kc" >/dev/null
security list-keychains -d user -s "$kc" $(security list-keychains -d user | tr -d '"')

ident() { security find-identity -v ${2:+-p "$2"} "$kc" | awk -v k="$1" 'index($0, k) {print $2; exit}'; }
app=$(ident "Developer ID Application" codesigning)
inst=$(ident "Developer ID Installer")
[ -n "$app" ] || { echo "::error::no Developer ID Application identity in MACOS_SIGN_P12"; exit 1; }
[ -n "$inst" ] || echo "::warning::no Developer ID Installer identity in MACOS_SIGN_P12: no .pkg"
{
  echo "MACOS_SIGN_IDENTITY=$app"
  echo "MACOS_INSTALLER_IDENTITY=$inst"
} >> "$GITHUB_ENV"
