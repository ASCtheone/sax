import { Page } from '../types';

export const saxvm: Page = {
  slug: 'saxvm',
  title: 'Micro-VMs (saxvm)',
  summary: 'Run a container in its own lightweight VM with its own kernel, for code you do not trust.',
  blocks: [
    {
      kind: 'p',
      text:
        'Ordinary containers share the host\'s kernel. A kernel bug or a misconfiguration can let code escape. **saxvm** is a container runtime that puts each container in its own lightweight VM, with its own kernel, on Cloud Hypervisor. You use it from the Docker API like any runtime, and agent sandboxes can use it too.',
    },
    { kind: 'h2', text: 'Run a container in a VM' },
    {
      kind: 'p',
      text: 'Ask for VM isolation, or name the runtime directly. Both do the same:',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cm run --rm --isolation vm alpine uname -r      # the guest kernel, not the host's
sax cm run --rm --runtime saxvm alpine uname -r`,
    },
    { kind: 'h2', text: 'Requirements' },
    { kind: 'h3', text: 'Linux' },
    {
      kind: 'list',
      items: [
        '**KVM**: `/dev/kvm`, from the `kvm_intel` or `kvm_amd` module.',
        'The **rootful** engine (the `sax-engine` service), not the rootless one.',
        'The `sax-vm` package, next to `sax-cm`.',
      ],
    },
    { kind: 'h3', text: 'macOS' },
    {
      kind: 'p',
      text:
        'On a Mac, saxvm runs inside the sax machine, using nested virtualization. That needs an **M3 or later** and **macOS 15 or later**. When the Mac supports it, the machine has `/dev/kvm` and `docker run --isolation vm` runs the container in its own VM inside the machine. The runtime ships in the machine; there is nothing to install.',
    },
    {
      kind: 'callout',
      tone: 'note',
      text: 'A micro-VM inside the Mac machine keeps its own clock. One that lives through a Mac sleep has stale time until it restarts.',
    },
    { kind: 'h2', text: 'Install on Linux' },
    {
      kind: 'p',
      text:
        'Install the `sax-vm` package next to `sax-cm`. It restarts the engine, which then lists the `saxvm` runtime.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sudo apt install ./sax-vm_*.deb      # Debian, Ubuntu
sudo dnf install ./sax-vm-*.rpm      # Fedora, RHEL
docker info | grep -i runtimes       # saxvm is listed
sax vm status`,
    },
    {
      kind: 'p',
      text:
        'The Linux tarball\'s `install.sh` installs saxvm too when the tarball carries it (a `vm/` directory). saxvm is not in the release assets yet; see [Installation](/guide/installation).',
    },
    {
      kind: 'p',
      text:
        'The package ships a guest kernel built for saxvm (Linux 6.18 LTS), Cloud Hypervisor and virtiofsd in `libexec/sax`, and the shim `containerd-shim-saxvm-v1` in `bin`.',
    },
    { kind: 'h2', text: 'Overrides: /etc/sax/saxvm.json' },
    {
      kind: 'p',
      text: '`/etc/sax/saxvm.json` overrides any of the runtime\'s parts and the VM\'s size:',
    },
    {
      kind: 'code',
      lang: 'json',
      title: '/etc/sax/saxvm.json',
      code: `{"kernel": "...", "cpus": 2, "memory_mib": 512, "max_cpus": 8, "max_memory_mib": 8192}`,
    },
    { kind: 'h2', text: 'sax vm' },
    {
      kind: 'p',
      text: 'The vm module has two commands:',
    },
    {
      kind: 'table',
      head: ['Command', 'What it does'],
      rows: [
        ['`sax vm status` (`st`)', 'Where the runtime is. On Linux it lists the shim and each part (`saxvm-agent`, `cloud-hypervisor`, `virtiofsd`, `vmlinux`) and exits with 1 if any is missing. On macOS it says saxvm runs inside the machine.'],
        ['`sax vm version` (`v`)', 'The module\'s version.'],
      ],
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax vm status
sxvm st          # the same`,
    },
    { kind: 'h2', text: 'Sandboxes in a VM' },
    {
      kind: 'p',
      text:
        'Add `--vm` to `sax cm sandbox run` to run an agent sandbox in its own micro-VM. It keeps everything else a sandbox does (the egress allow-list, the workspace at the same path, credentials outside the sandbox) and adds a kernel boundary. Agent images are made to run this way.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: 'sax cm sandbox run --vm --allow-preset image ghcr.io/asctheone/sax-agent:full claude',
    },
    {
      kind: 'p',
      text: 'See [Agent sandboxes](/guide/sandboxes) and [Agent images](/guide/agent-images).',
    },
  ],
};
