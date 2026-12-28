import { Page } from '../types';

export const troubleshooting: Page = {
  slug: 'troubleshooting',
  title: 'Troubleshooting',
  summary: 'Common problems with sessions, the engine, virtual networks and the Mac machine, and how to fix them.',
  blocks: [
    {
      kind: 'p',
      text:
        'Each entry below describes what you see, why it happens and what to do. If your problem is not here, check the logs first (the last section says where they are).',
    },

    { kind: 'h2', text: 'Sessions' },
    { kind: 'h3', text: 'I installed a new sax, but a session still behaves the old way' },
    {
      kind: 'p',
      text:
        'Each session runs in a daemon started from the sax binary that existed when the session was created. Installing a new sax does not replace running daemons, so existing sessions keep the old code. Test a fix in a fresh session:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax --version          # the new binary
sax --kill work        # end the old session (its shells stop)
sax -ca work           # a new session runs the new sax`,
    },

    { kind: 'h2', text: 'The container engine on Linux' },
    { kind: 'h3', text: 'sax-engine is not running' },
    {
      kind: 'p',
      text: 'sax reports that `sax-engine` is not running on this host when there is no `/run/sax/engine.sock`, or nothing answers on it. Start the service and look at its log:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo systemctl enable --now sax-engine
systemctl status sax-engine
journalctl -u sax-engine -n 50
sax cm machine status`,
    },
    {
      kind: 'p',
      text: 'The engine needs containerd and iptables. If the service fails at start, check that `containerd` is installed and running.',
    },
    { kind: 'h3', text: 'Permission denied on /run/sax/engine.sock' },
    {
      kind: 'p',
      text:
        'Only root and members of the `sax` group may open the socket. Add yourself, then log out and in again; the new group does not apply to shells that are already open.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo usermod -aG sax "$USER"
# log out and in again, then:
id -nG | tr ' ' '\\n' | grep -x sax`,
    },
    {
      kind: 'callout',
      tone: 'warn',
      text: 'The `sax` group is equivalent to root on that host. Add only users you would give sudo.',
    },
    { kind: 'h3', text: 'The docker CLI talks to the wrong engine' },
    {
      kind: 'p',
      text:
        '`DOCKER_HOST`, when it is set, wins over any docker context. `sax cm context` warns about it, but a value in your shell profile keeps overriding it. Unset it, or point it at sax:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `echo "$DOCKER_HOST"
unset DOCKER_HOST
sax cm context ls          # the current context is marked
sax cm context             # switch to sax`,
    },
    {
      kind: 'p',
      text: 'For tools that ignore contexts and always use `/var/run/docker.sock`, `sax cm context link` links that path to the sax engine (with sudo).',
    },
    { kind: 'h3', text: 'Rootless: ports below 1024 do not publish' },
    {
      kind: 'p',
      text:
        'The rootless engine opens published ports on the host as your user, and unprivileged users cannot bind ports below 1024. Lower the limit with `sysctl net.ipv4.ip_unprivileged_port_start`, or publish a higher port and let a reverse proxy listen on 80 and 443.',
    },
    { kind: 'h3', text: 'Rootless on Ubuntu 24.04 and later' },
    {
      kind: 'p',
      text:
        'These releases restrict unprivileged user namespaces. The installers load an AppArmor profile, `sax-rootlesskit`, that lets sax\'s rootlesskit create one. Like Ubuntu\'s own profile for its rootlesskit, it lets any local user get a user namespace through that binary. If nobody on the host uses rootless mode, remove `/etc/apparmor.d/sax-rootlesskit` and unload it with `apparmor_parser -R`.',
    },

    { kind: 'h2', text: 'Virtual networks' },
    { kind: 'h3', text: 'sax warns that supervision is blocked' },
    {
      kind: 'p',
      text:
        'On Linux, each pane runs under a seccomp supervisor. Where that is blocked, by Yama `ptrace_scope` 2 or higher or by a container\'s default seccomp profile, sax warns and falls back to `LD_PRELOAD`. That fallback covers programs linked against libc only, so Go and static binaries are not on the virtual network. Check the setting:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'cat /proc/sys/kernel/yama/ptrace_scope',
    },
    {
      kind: 'p',
      text: 'The supervisor also needs Linux 5.9 or later, and the system C compiler to build it once (`apt install build-essential` if it is missing).',
    },
    { kind: 'h3', text: 'An Apple binary ignores the network on macOS' },
    {
      kind: 'p',
      text:
        'Apple\'s own binaries, such as `/usr/bin/curl`, bypass the interpose library, so they do not see virtual IPs or router names. Use a Homebrew or nvm build of the tool, or a Go binary. sax does keep `zsh`, `sh -c` scripts, `#!/usr/bin/env` scripts and `python3` on the network (it runs the real Python of your Command Line Tools or Xcode instead of the stub).',
    },

    { kind: 'h2', text: 'The Mac machine' },
    { kind: 'h3', text: 'The clock is wrong in a container after the Mac slept' },
    {
      kind: 'p',
      text:
        'The guest\'s clock stands still while the Mac sleeps. The machine checks every 30 seconds and sets the guest clock after a sleep (and every 10 minutes), retrying until it works, so the machine catches up within a minute. A saxvm VM inside the machine keeps its own clock: a VM container that lived through a sleep has stale time until it restarts.',
    },

    { kind: 'h2', text: 'systemd units' },
    { kind: 'h3', text: 'An engine restart restarts my whole stack, or kills a backup' },
    {
      kind: 'p',
      text:
        'Units written by `sax cmm systemd` before v1.19.0 had `Requires=sax-engine.service`, so every engine restart stopped and restarted the stack. Backup units written before v1.19.1 required it too, so an engine restart killed a running backup, and they had no retries or failure alerts. Check, and regenerate if you see `Requires=`:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `grep -H "sax-engine" /etc/systemd/system/sax-cmm-*.service
cd /srv/shop
sudo sax cmm systemd -o /etc/systemd/system --backup daily --backup-dir /var/backups/sax --keep 14
sudo systemctl daemon-reload`,
    },

    { kind: 'h2', text: 'Where the logs are' },
    {
      kind: 'table',
      head: ['What', 'Where'],
      rows: [
        ['The engine (Linux)', '`journalctl -u sax-engine`'],
        ['BuildKit (Linux)', '`journalctl -u sax-buildkitd`'],
        ['The monitor', '`journalctl -u sax-monitor`'],
        ['A scheduled backup', '`journalctl -u sax-cmm-<project>-backup`'],
        ['A Mac machine', '`~/.sax/machines/<name>/daemon.log`, `machine.log` and `console.log`'],
      ],
    },
    {
      kind: 'p',
      text: 'For a quick look at engine warnings today: `journalctl -u sax-engine -p warning --since today`.',
    },
  ],
};
