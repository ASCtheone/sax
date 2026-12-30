#!/usr/bin/env bash
# Package sax for one Mac architecture: sign (Developer ID, hardened
# runtime; sax-machine with the virtualization entitlement), notarize,
# and build sax-darwin-ARCH.tar.gz and sax-VERSION-darwin-ARCH.pkg (the
# core: sax and ss) and the module archives sax-MODULE-darwin-ARCH.tar.gz.
#
# Usage: packaging/macos/package.sh ARCH DIST VERSION
#   DIST holds sax-darwin-ARCH and ss-darwin-ARCH (replaced by the signed
#   ones), and optionally the modules sax-{term,cm,vm,k}-darwin-ARCH (turned
#   into signed sax-MODULE-darwin-ARCH.tar.gz archives); the tarball and
#   pkg are written there too.
#
# Layout. The core (the pkg installs it under /usr/local/sax and links
# bin/sax and bin/ss into /usr/local/bin; Homebrew installs it under its
# keg):
#   bin/sax, bin/ss
# The cm module (sxp -i cm unpacks it into ~/.sax/modules/VERSION):
#   bin/sax-cm
#   libexec/sax/sax-machine, libexec/sax/sax-build     (arm64: the machine)
#   share/sax/machine/initrd.gz                         (arm64: the engine)
# The k module:
#   bin/sax-k
#   share/sax/k/sax-k-linux-arm64                       (the machine's node agent)
#
# Env, all optional (without them: ad-hoc signed, not notarized, no pkg):
#   MACOS_SIGN_IDENTITY       Developer ID Application identity (name or SHA-1)
#   MACOS_INSTALLER_IDENTITY  Developer ID Installer identity, for the pkg
#   MACOS_KEYCHAIN            the keychain holding them
#   MACOS_NOTARY_KEY          base64 App Store Connect API key (.p8)
#   MACOS_NOTARY_KEY_ID, MACOS_NOTARY_ISSUER
#   MACOS_NOTARY_PROFILE      instead of the key: a notarytool keychain profile
#                             (xcrun notarytool store-credentials NAME ...)
#   MACOS_NOTARY_TIMEOUT      how long to wait for Apple (default 2h)
#   SAX_PKG_UNSIGNED=1        build an unsigned pkg anyway (local tests)
set -euo pipefail

if [ "$#" -ne 3 ]; then
  echo "usage: $0 ARCH DIST VERSION" >&2
  exit 2
fi
arch=$1 dist=$(cd "$2" && pwd) version=$3
repo=$(cd "$(dirname "$0")/../.." && pwd)
case "$arch" in arm64 | amd64) ;; *) echo "error: arch '$arch'" >&2; exit 1 ;; esac
pkgversion=${version#v}
[[ "$pkgversion" =~ ^[0-9]+\.[0-9]+\.[0-9]+ ]] || pkgversion=0.0.0

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage="$work/root"
mkdir -p "$stage/bin"
cp "$dist/sax-darwin-$arch" "$stage/bin/sax"
cp "$dist/ss-darwin-$arch" "$stage/bin/ss"

# the container machine's files, for the cm module: the guest is arm64, so
# Apple silicon only
machine="$work/machine"
if [ "$arch" = arm64 ]; then
  mkdir -p "$machine/libexec/sax" "$machine/share/sax/machine"
  (cd "$repo/machine" && GOARCH=arm64 CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o "$machine/libexec/sax/sax-machine" ./cmd/sax-machine)
  (cd "$repo/engine" && GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$machine/libexec/sax/sax-build" ./cmd/sax-build)
  VERSION=$version "$repo/machine/build-initrd.sh" "$work/initrd" >/dev/null
  cp "$work/initrd/initrd.gz" "$machine/share/sax/machine/initrd.gz"
fi

# no extended attributes (quarantine, provenance) or AppleDouble files in
# the tarball and pkg
export COPYFILE_DISABLE=1
xattr -cr "$stage" 2>/dev/null || true
[ ! -d "$machine" ] || xattr -cr "$machine" 2>/dev/null || true

# --- sign ---
kc=()
[ -n "${MACOS_KEYCHAIN:-}" ] && kc=(--keychain "$MACOS_KEYCHAIN")
sign() { # sign FILE [ENTITLEMENTS]
  local ent=()
  [ -n "${2:-}" ] && ent=(--entitlements "$2")
  if [ -n "${MACOS_SIGN_IDENTITY:-}" ]; then
    codesign --force --options runtime --timestamp ${kc[@]+"${kc[@]}"} ${ent[@]+"${ent[@]}"} -s "$MACOS_SIGN_IDENTITY" "$1"
  else
    codesign --force ${ent[@]+"${ent[@]}"} -s - "$1"
  fi
}
sign "$stage/bin/sax"
sign "$stage/bin/ss"
if [ -d "$machine/libexec/sax" ]; then
  sign "$machine/libexec/sax/sax-machine" "$repo/machine/vz.entitlements"
  sign "$machine/libexec/sax/sax-build"
  for f in "$machine"/libexec/sax/*; do codesign --verify --strict "$f"; done
fi
for f in $(find "$stage" -type f -perm -u+x); do codesign --verify --strict "$f"; done

# --- modules: DIST/sax-MODULE-darwin-ARCH (go build -tags sax_MODULE), each
# laid out like the prefix; cm carries the machine's files too ---
mods=()
for m in term cm vm k; do
  [ -f "$dist/sax-$m-darwin-$arch" ] || continue
  d="$work/mod-$m"
  mkdir -p "$d/bin"
  cp "$dist/sax-$m-darwin-$arch" "$d/bin/sax-$m"
  if [ "$m" = cm ] && [ -d "$machine/libexec/sax" ]; then
    cp -R "$machine/libexec" "$machine/share" "$d/" # signed above
  fi
  if [ "$m" = k ]; then
    # the Linux sax-k that sax k join puts in the sax machine (arm64, as
    # the machine is on either Mac)
    mkdir -p "$d/share/sax/k"
    (cd "$repo/kube" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X main.version=$version" -o "$d/share/sax/k/sax-k-linux-arm64" ./cmd/sax-k)
  fi
  xattr -cr "$d" 2>/dev/null || true
  sign "$d/bin/sax-$m"
  mods+=("$m")
done

# --- notarize ---
notary=()
if [ -n "${MACOS_NOTARY_KEY:-}" ] && [ -n "${MACOS_SIGN_IDENTITY:-}" ]; then
  : "${MACOS_NOTARY_KEY_ID:?}" "${MACOS_NOTARY_ISSUER:?}"
  printf '%s' "$MACOS_NOTARY_KEY" | base64 --decode > "$work/notary.p8"
  notary=(--key "$work/notary.p8" --key-id "$MACOS_NOTARY_KEY_ID" --issuer "$MACOS_NOTARY_ISSUER")
elif [ -n "${MACOS_NOTARY_PROFILE:-}" ] && [ -n "${MACOS_SIGN_IDENTITY:-}" ]; then
  notary=(--keychain-profile "$MACOS_NOTARY_PROFILE")
fi
notarize() { # notarize FILE (a zip or pkg)
  [ ${#notary[@]} -gt 0 ] || { echo "not notarized: $(basename "$1") (no MACOS_NOTARY_KEY)" >&2; return 0; }
  local out id status
  # a non-zero exit (Invalid, a timeout) still prints the log below. A
  # team's first submissions can sit "In Progress" for an hour or more.
  out=$(xcrun notarytool submit "$1" "${notary[@]}" --wait --timeout "${MACOS_NOTARY_TIMEOUT:-2h}" --output-format json) || true
  id=$(plutil -extract id raw - <<<"$out" 2>/dev/null || true)
  status=$(plutil -extract status raw - <<<"$out" 2>/dev/null || echo "no answer: $out")
  if [ "$status" != Accepted ]; then
    [ -z "$id" ] || xcrun notarytool log "$id" "${notary[@]}" >&2 || true
    echo "error: notarization of $(basename "$1"): $status" >&2
    return 1
  fi
  echo "notarized $(basename "$1") ($id)" >&2
}
# one submission for sax and its modules
mkdir -p "$work/notarize"
cp -R "$stage" "$work/notarize/sax"
for m in ${mods[@]+"${mods[@]}"}; do cp -R "$work/mod-$m" "$work/notarize/"; done
ditto -c -k "$work/notarize" "$work/notarize.zip"
notarize "$work/notarize.zip"

cp "$stage/bin/sax" "$dist/sax-darwin-$arch"
cp "$stage/bin/ss" "$dist/ss-darwin-$arch"
tar -C "$stage" -czf "$dist/sax-darwin-$arch.tar.gz" .
for m in ${mods[@]+"${mods[@]}"}; do
  tar -C "$work/mod-$m" -czf "$dist/sax-$m-darwin-$arch.tar.gz" .
  rm "$dist/sax-$m-darwin-$arch"
done

# --- pkg ---
if [ -z "${MACOS_INSTALLER_IDENTITY:-}" ] && [ "${SAX_PKG_UNSIGNED:-}" != 1 ]; then
  echo "no MACOS_INSTALLER_IDENTITY: no .pkg" >&2
  exit 0
fi
pkg="$dist/sax-$pkgversion-darwin-$arch.pkg"
# its own prefix, so the pkg never resets /usr/local/{bin,share,libexec}'s
# owner (Homebrew's, on Intel); the postinstall links sax and ss
pkgbuild --root "$stage" --install-location /usr/local/sax --identifier io.github.asctheone.sax \
  --version "$pkgversion" --scripts "$repo/packaging/macos/scripts" --filter '\.DS_Store$' \
  "$work/sax-component.pkg" >/dev/null
if pkgutil --payload-files "$work/sax-component.pkg" | grep -q '/\._'; then
  # AppleDouble files from an attribute xattr -c couldn't remove (macOS's
  # com.apple.provenance, in sandboxed shells)
  echo "${CI:+::error::}the pkg's payload holds ._ files" >&2
  [ -z "${CI:-}" ] || exit 1
fi
# installable only on the architecture it was built for
hostarch=arm64
[ "$arch" = amd64 ] && hostarch=x86_64
productbuild --synthesize --package "$work/sax-component.pkg" "$work/distribution.xml" >/dev/null
sed -i '' -E "s/hostArchitectures=\"[^\"]*\"/hostArchitectures=\"$hostarch\"/" "$work/distribution.xml"
grep -q "hostArchitectures=\"$hostarch\"" "$work/distribution.xml" || { echo "error: no hostArchitectures in the distribution" >&2; exit 1; }
sign_pkg=()
[ -n "${MACOS_INSTALLER_IDENTITY:-}" ] && sign_pkg=(${kc[@]+"${kc[@]}"} --sign "$MACOS_INSTALLER_IDENTITY")
productbuild --distribution "$work/distribution.xml" --package-path "$work" ${sign_pkg[@]+"${sign_pkg[@]}"} "$pkg" >/dev/null
if [ -n "${MACOS_INSTALLER_IDENTITY:-}" ]; then
  notarize "$pkg"
  [ ${#notary[@]} -eq 0 ] || xcrun stapler staple "$pkg"
fi
echo "built $pkg" >&2
