# Mac packaging

`release.yml` runs `package.sh` on each Mac leg. It signs the binaries with a Developer ID, notarizes them, and builds:

- **`sax-darwin-ARCH`** and **`ss-darwin-ARCH`**: the signed binaries. `sax update` uses these.
- **`sax-darwin-ARCH.tar.gz`**: `bin/sax` and `bin/ss`. On arm64 it also holds the container machine: `libexec/sax/sax-machine` (with the virtualization entitlement), `libexec/sax/sax-build` and `share/sax/machine/initrd.gz`, which carries this version's engine. The Homebrew formula installs this tarball.
- **`sax-VERSION-darwin-ARCH.pkg`**: the same files under `/usr/local/sax`, with `sax` and `ss` linked into `/usr/local/bin` by its postinstall script. It is signed with the Installer identity, notarized and stapled, and it installs only on the architecture it was built for. The pkg keeps to its own prefix, so it never changes the owner of `/usr/local/bin` and the rest, which Homebrew owns on Intel Macs.

The guest kernel and root filesystem aren't packaged. `sax cm machine start` downloads them from the `guest-v*` release pinned in `internal/machine/guest_pin.go` (`machine/pin-guest.sh TAG`) and checks each file's sha256 before using it.

Without the secrets below, a release still builds. The binaries are then ad-hoc signed and not notarized, and no `.pkg` is made.

## Secrets (repository settings → Secrets and variables → Actions)

| Secret | What |
|---|---|
| `MACOS_SIGN_P12` | base64 of one `.p12` holding the **Developer ID Application** and **Developer ID Installer** certificates with their private keys |
| `MACOS_SIGN_P12_PASSWORD` | the `.p12`'s export password |
| `MACOS_NOTARY_KEY` | base64 of an App Store Connect API key (`AuthKey_XXXX.p8`) |
| `MACOS_NOTARY_KEY_ID` | that key's ID |
| `MACOS_NOTARY_ISSUER` | the issuer ID shown above the keys list |

### Creating them

1. **Certificates** (needs the Account Holder role): developer.apple.com → Certificates, Identifiers & Profiles → Certificates → **+**.
   - Create a **Developer ID Application** certificate and a **Developer ID Installer** certificate, each from a certificate signing request made in Keychain Access (Certificate Assistant → Request a Certificate From a Certificate Authority, saved to disk).
   - Download both certificates and double-click them, so they land in your login keychain next to their keys.
2. **One `.p12`:** in Keychain Access → My Certificates, select both "Developer ID …" entries → File → Export Items… → `sax-signing.p12`, with a strong password.
3. **API key for notarization:** appstoreconnect.apple.com → Users and Access → Integrations → App Store Connect API → Team Keys → **+**, with access **Developer**. Download the `.p8`; it can be downloaded only once. Note its Key ID and the Issuer ID.
4. **Store them** from this checkout. `gh` reads each value from stdin, so none of them reaches your shell history:

   ```sh
   base64 -i sax-signing.p12 | gh secret set MACOS_SIGN_P12
   gh secret set MACOS_SIGN_P12_PASSWORD          # prompts
   base64 -i AuthKey_XXXX.p8 | gh secret set MACOS_NOTARY_KEY
   gh secret set MACOS_NOTARY_KEY_ID              # prompts
   gh secret set MACOS_NOTARY_ISSUER              # prompts
   ```

   Then delete the `.p12` and `.p8` files, or move them somewhere safe. The certificates stay in your keychain.

### In CI

`keychain.sh` imports the `.p12` into a throwaway keychain. It passes the identities to `package.sh` by SHA-1 hash, so no name or team ID appears in the public log, and the keychain is deleted after the job.

Each notarization waits up to 2 hours (`MACOS_NOTARY_TIMEOUT`, a notarytool duration such as `90m`). Apple can hold a team's first submissions for an hour or more; later ones usually take minutes.

## Locally

```sh
SAX_PKG_UNSIGNED=1 packaging/macos/package.sh arm64 dist v0.0.0   # ad-hoc signed, unsigned pkg
MACOS_SIGN_IDENTITY="Developer ID Application: …" MACOS_INSTALLER_IDENTITY="Developer ID Installer: …" \
  packaging/macos/package.sh arm64 dist v1.2.3                     # signed with your own keychain
```

`dist` must hold `sax-darwin-ARCH` and `ss-darwin-ARCH`.

To notarize locally too, save the API key in a notarytool keychain profile once and name it in `MACOS_NOTARY_PROFILE`:

```sh
xcrun notarytool store-credentials sax-notary --key AuthKey_XXXX.p8 --key-id KEY_ID --issuer ISSUER_ID
MACOS_NOTARY_PROFILE=sax-notary MACOS_SIGN_IDENTITY=… MACOS_INSTALLER_IDENTITY=… \
  packaging/macos/package.sh arm64 dist v1.2.3
```

## Uninstalling a pkg install

```sh
sudo rm -f /usr/local/bin/{sax,ss,sxp,sxcm,sxvm,sxk}
sudo rm -rf /usr/local/sax
sudo pkgutil --forget io.github.asctheone.sax
```
