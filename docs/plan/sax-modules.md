# sax modules: a small core and installable modules

Status: part 1 done, part 2 in progress (roadmap 8.1 part 2). Decisions agreed on 2026-12-15.

## Goal

`sax` becomes a small core that installs, updates and runs modules:

```sh
sxp                 # every module: installed version, latest version
sxp -i cm           # install cm, or update it (same as: sax plugin --install cm)
sxcm machine start  # same as: sax cm machine start
```

| Module | What it holds | Short command |
|---|---|---|
| core | `sax plugin`, `sax update`, version, help, dispatch | `sxp` |
| term | the terminal: sessions, attach, `sax mcp`, nx, cuc, vnet (`sax net`), themes, completion | (plain `sax`) |
| cm | containers: `sax cm`, `sax cmm`, and the machine payload (Mac: sax-machine, sax-build, initrd) | `sxcm` |
| vm | the saxvm runtime only: what sandboxes run on (Linux: shim, agent, Cloud Hypervisor, virtiofsd, kernel; Mac: shim and agent, carried into the machine) | `sxvm` |

## Decisions

- **Lockstep versions.** A release publishes core and every module at one version. A module is always installed at the version of the core that runs it. Updating means updating the core first (by itself, the Mac pkg by installing the new pkg, or brew, apt or dnf when they manage it), then the installed modules follow.
- **Core only by default.** The Mac pkg, Homebrew and the Linux packages install the core. `sax` with no module installed offers to install term.
- **Missing module: ask, then install.** `sxcm machine start` without cm asks "cm isn't installed (44 MB). Install it now? [Y/n]". Without a terminal (scripts, CI) it prints `sxp -i cm` and exits with an error.
- **vm is the runtime only.** Sandbox commands stay under `sxcm sandbox`. `sxvm` reports and manages the runtime (`sxvm status`, `sxvm version`).

## Design

### One binary per module, found by name

The core runs `sax-<module>` (`sax-term`, `sax-cm`, `sax-vm`) with the remaining arguments: `syscall.Exec` on Unix, a child process with the same stdio and exit code on Windows. `sxcm`, `sxvm` and `sxp` are links to the core, which reads its own name (`argv[0]`), as `ss` could later.

A module is looked up in:

1. `$SAX_MODULES` (tests, development);
2. `~/.sax/modules/<version>/` (what `sxp -i` installs, per user, no root needed);
3. the package's `libexec/sax/` (packaged modules, e.g. a "full" package later).

Every module answers `sax-<module> --module-version` with its version, so `sxp` can show it and refuse a module of another version.

### Signed manifest

Each release publishes `modules.json` and `modules.json.sig`:

```json
{"version": "v1.15.0",
 "modules": {"cm": {"darwin-arm64": {"url": "…/sax-cm-darwin-arm64.tar.gz", "sha256": "…", "size": 45000000}}}}
```

The signature is ed25519. The private key is a GitHub secret (`SAX_RELEASE_SIGNING_KEY`), and its public key is compiled into the core. The core checks the signature, then each download's sha256, before unpacking. The core's own self-update uses the same check (today it checks nothing).

### Packaging

- **Mac:** a module is a tarball of binaries that are already signed and notarized in CI. sax downloads it itself, so the files carry no quarantine flag and Gatekeeper doesn't prompt. The machine's initrd is split: cm's initrd plus, when vm is installed, vm's own cpio, appended (Linux unpacks several initramfs archives one after the other).
- **Linux, package installs:** the deb and rpm stay split (`sax`, `sax-cm`, `sax-vm`). `sxp -i cm` on a package-managed install prints, or with consent runs, `sudo apt install sax-cm` or `sudo dnf install sax-cm`.
- **Linux, tarball installs:** `sxp -i cm` installs the rootless engine per user.
- **Windows:** modules are zips. cm brings the WSL machine.

## Parts

1. **The split, no downloads yet.** Build tags give four binaries from today's code: core (`-tags sax_core`), `sax-term`, `sax-cm` and `sax-vm` (`-tags sax_term`, …). The default build is still the whole of sax. Also in this part: core dispatch, the argv[0] names, and `sxp` listing the modules with their versions. Packages still ship the whole build, with `sxp`, `sxcm` and `sxvm` linked to it, so nothing else changes for users.
   - `sax cmm` stays in term: it runs compose services as sax sessions on sax networks. `machine_client.go` holds what term and cm share: a machine's Docker API and BuildKit.
   - `sxp -i` answers "not available yet" until part 2.
2. **Signed manifest and `sxp -i`.** The signing key, `modules.json` in release.yml, download and verify, install and update, the prompt on a missing module, the core's self-update through the same check.
   - Each release publishes `sax-<module>-<os>-<arch>.tar.gz`. These are laid out like a prefix (`bin/sax-cm`, plus on Apple silicon `libexec/sax/` and `share/sax/machine/`), and the Mac ones are signed and notarized with sax. `cmd/sax-release manifest` lists them, with the core binaries for self-update, in `modules.json` and signs it (`SAX_RELEASE_SIGNING_KEY`). The public key is `internal/modules/release_keys.txt`.
   - `sxp -i` installs into `~/.sax/modules/<version>/` and removes older versions. Archive entries may only be files and directories inside that folder. Size and sha256 are checked before anything is unpacked.
   - With no trusted key built in, `sxp -i` and the prompt refuse, and `sax update` keeps its old unverified path. Once a key is there, `sax update` goes through the manifest too.
3. **Core-only packages.** pkg, Homebrew, deb and rpm (plus the `sax-cm` and `sax-vm` packages), Windows. The machine's initrd is split between cm and vm.
   - Done (3a): the release binaries (so `install.sh`, the Windows installer and `sax update`), the Mac pkg and Homebrew are the core (`-tags sax_core`). The machine's files moved into the cm module, and the pkg's postinstall removes the copy older pkgs left in `/usr/local/sax`. Updating a sax that has modules built in installs those modules, so nothing the user had goes missing.
   - Done (3b): the deb and rpm packages are `sax` (the core), `sax-term`, `sax-cm` (the module, the engine and its services) and `sax-vm` (now depending on `sax-cm`), all at one version. Modules go in `/usr/libexec/sax`, where the core finds them. The Linux tarball installs the core and its modules the same way. A sax installed from deb or rpm leaves updates to apt or dnf.
   - Done (3c): the Mac pkg updates itself. The release also signs `packages.json`, listing the pkgs (apart from `modules.json`, which sax 1.16 rejects with a name it doesn't know). A pkg install's `sax update` or `sxp -i` downloads the pkg, checks its sha256 against that list, checks with `pkgutil` that it is notarized and signed by the running sax's Developer ID team, and runs `sudo installer`. Without a terminal it says to run `sax update` in one.
   - Next: the initrd split.
4. **Smaller payload.**
   - Done in part 1: the initrd's second copy of sax-init, `/bin/sax-init`, is now a symlink to `/init`, which keeps it on the guest's PATH for clock sync (21.4 MB → 18.7 MB).
   - Later: the engine's `POST /build`, so the Mac needs no `sax-build`.

## Names

- **Short names** (`sxp`, `sxcm`, `sxvm`) are links to the core; it reads its argv[0] (`modules.Alias`).
- **Help follows the name typed.** The core puts how the command was typed in `SAX_PROG` ("sxcm" or "sax cm", from `modules.InvokedAs`) before it runs the module; a module binary (`sax-cm`) keeps it. `modules.Says` rewrites "sax cm" (not "sax cmm") in help and error messages, and `modules.Usage` adds "sxcm is short for sax cm.".
- **Short forms** (`modules.Expand`): plugin `ls`, `i`; cm `b`, `ctx`, `sb`, `m`; cm machine `up`, `down`, `st`, `sh`; vm `st`, `v`. Only the first word of each level is expanded.

## Open risks

- Existing `sax mcp` setups point at the `sax` binary. Dispatch keeps `sax mcp` working, but the term module has to be installed. The first run offers it.
- The session daemon keeps its old binary (see the "daemon binary is sticky" memory). After a term update, `sxp` should say that running sessions keep the old version until they restart.
