import { Page } from '../types';

export const composeCluster: Page = {
  slug: 'compose-cluster',
  title: 'Compose on a sax k cluster',
  summary: 'Deploy a compose project to a sax k cluster with sax cmm --k: Deployments, Services, claims, ConfigMaps and Secrets made from compose.yaml.',
  blocks: [
    {
      kind: 'p',
      text:
        'The compose file you run on your laptop can go to a sax k cluster as it is. With `--k`, `sax cmm` converts the project into Kubernetes objects, in the spirit of kompose, and applies them through `sax k`. It needs the k module (`sxp -i k`).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm config --k                 # the objects, as YAML; nothing is applied
sax cmm up --k -n shop             # apply them in the namespace shop
sax cmm ps --k -n shop             # the project's pods
sax cmm down --k -n shop           # delete them (claims and their data stay)
sax cmm down --k -v -n shop        # ... and the claims too`,
    },
    {
      kind: 'p',
      text:
        'Every `--k` command takes `--kubeconfig FILE`, `--context NAME` and `-n NAMESPACE`. Without them it uses what `sax k` uses: `$KUBECONFIG`, `~/.kube/config`, then this machine\'s admin kubeconfig, and its namespace.',
    },
    { kind: 'h2', text: 'What becomes what' },
    {
      kind: 'table',
      head: ['compose', 'on the cluster'],
      rows: [
        ['a service', 'a Deployment named after it: `deploy.replicas` (or `scale`), `environment`, `entrypoint` and `command`, `working_dir`, `user` (numeric uid[:gid]), `privileged`, `read_only`, `cap_add`/`cap_drop`, `extra_hosts`, `stop_grace_period`, `pull_policy`'],
        ['`healthcheck`', 'a readiness probe (compose\'s healthy is the pod\'s ready; docker does not restart an unhealthy container, so it is no liveness probe)'],
        ['`deploy.resources`, `cpus`, `mem_limit`', 'limits; reservations and `mem_reservation` become requests'],
        ['`ports` and `expose`', 'a Service named after the service, so the others reach it by name as in compose. ClusterIP, or NodePort when a port is published: a published port in 30000-32767 is kept as the node port, any other is picked by the cluster'],
        ['a named volume', 'a PersistentVolumeClaim of the `local-path` class, 1Gi unless `x-sax-k.size` (or `driver_opts.size`) says; an external volume is a claim that must exist'],
        ['an anonymous volume, `tmpfs`', 'an emptyDir (in memory for tmpfs)'],
        ['`configs`, `secrets`', 'ConfigMaps and Secrets (from `content`, `environment` or `file`), each mounted as one file at its target'],
        ['`x-sax-k.runtime: vm`', '`runtimeClassName: saxvm`: the service\'s pods run in micro-VMs'],
        ['labels', 'pod annotations'],
      ],
    },
    {
      kind: 'code',
      lang: 'yaml',
      title: 'compose.yaml',
      code: `services:
  db:
    image: postgres:17
    volumes: [data:/var/lib/postgresql/data]
    x-sax-k:
      runtime: vm          # this service in micro-VMs
volumes:
  data:
    x-sax-k:
      size: 10Gi`,
    },
    { kind: 'h2', text: 'What does not carry over' },
    {
      kind: 'list',
      items: [
        '**Bind mounts are refused.** The files are on this machine, not on the cluster\'s nodes, and a hostPath would tie the pod to whichever node has them. Use a named volume, or `configs` for files.',
        'A service without an `image` is refused: the cluster cannot use a local build. Build, push, and set `image`.',
        '`depends_on` is ignored, with a note: the pods start together and must retry until what they need is up.',
        '`restart: no` and `on-failure` become Always (a Deployment\'s pods always restart), with a note.',
        'A service writing a named volume is replaced stop-first (strategy Recreate), as `sax cmm up --rollout` does, unless `deploy.update_config.order` is `start-first`.',
        '`network_mode`, `devices` and `gpus` are dropped with a note; `volumes_from` and `deploy.mode: global` are refused.',
      ],
    },
    { kind: 'h2', text: 'Ownership' },
    {
      kind: 'p',
      text:
        'Every object carries `app.kubernetes.io/managed-by=sax-cmm` and `sax-cmm/project=<project>`. `down --k` deletes exactly the objects with both, `ps --k` lists the pods with both, and `up --k --remove-orphans` deletes the project\'s objects the files no longer have (never claims). `up --k` refuses to take over an object of the same name another project or tool made: give each project its own namespace with `-n`.',
    },
    {
      kind: 'callout',
      tone: 'note',
      text: 'Objects are applied with `sax k apply` (client-side apply). Look at them with `sax k get all -l sax-cmm/project=<project>`.',
    },
    { kind: 'h2', text: 'A tab per pod' },
    {
      kind: 'p',
      text:
        '`sax kview` opens a sax session with one tab per pod of a namespace or a label selector. Each tab follows the pod\'s logs (`sax k logs -f`, every container, prefixed); with `--exec` each tab is a shell in the pod instead (`sax k exec -it`, running pods only). Ctrl-C in a tab leaves a shell to look further.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax kview -n shop                      # session k-shop: a tab per pod, following its logs
sax kview -n shop -l app=web --exec    # session k-shop-app-web: a shell in each web pod
sax kview -A -d                        # every namespace; open it, stay here
sax cmm view --k -n shop               # the compose project's pods (session cmmk-<project>)`,
    },
    {
      kind: 'list',
      items: [
        'The session is `k-<namespace>[-<selector>]` (`k-all` with `-A`), or `--name`. Reattach with `sax -a NAME`.',
        'Running it again adds tabs for new pods (after a rollout, say) and leaves open tabs alone. A tab whose pod is gone ends with its logs; close it with Ctrl+S X.',
        'It takes `--kubeconfig`, `--context`, `-c CONTAINER` and `--shell SH` (default `sh`) as `sax k` does, and attaches when run in a terminal unless `-d`.',
        'A session of that name it did not open is left alone.',
      ],
    },
  ],
};
