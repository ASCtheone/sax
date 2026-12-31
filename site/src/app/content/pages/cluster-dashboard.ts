import { Page } from '../types';

export const clusterDashboard: Page = {
  slug: 'cluster-dashboard',
  title: 'The sax k dashboard',
  summary: 'A small web dashboard for a sax k cluster: nodes, workloads, pods and their logs, services, claims, custom resources, live.',
  blocks: [
    {
      kind: 'p',
      text:
        '`sax k dashboard` serves a web page of a cluster, on this machine. It shows the nodes (Ready, CPU and memory, pods), what is wrong, the workloads, pods, services, ingresses, claims, events and custom resources, and updates as the cluster changes. It needs the k module (`sxp -i k`).',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax k dashboard                          # this machine's cluster, on a free local port
sax k dashboard --listen 127.0.0.1:8099  # a port of your choosing
sax k dashboard --kubeconfig ~/.kube/prod --context ops`,
    },
    {
      kind: 'p',
      text:
        'It prints a URL with a token: open it in a browser. The token is new each run; the browser keeps it as a cookie and the address bar drops it. Ctrl-C stops the dashboard. Without `--kubeconfig` it uses what `sax k` uses: `$KUBECONFIG`, `~/.kube/config`, then this machine\'s admin kubeconfig.',
    },
    {
      kind: 'callout',
      tone: 'warn',
      title: 'It acts with your kubeconfig\'s rights',
      text:
        'Every request goes to the cluster with the credentials of the kubeconfig it was started with, often the admin\'s. Whoever has the URL can scale, restart and delete with those rights. It listens on 127.0.0.1 unless told otherwise; `--listen` on another address serves plain HTTP to the network, and it warns you.',
    },
    { kind: 'h2', text: 'Pages' },
    {
      kind: 'table',
      head: ['page', 'shows', 'actions'],
      rows: [
        ['Overview', 'nodes with CPU and memory (from metrics.k8s.io), pods per node, namespaces, problems: NotReady nodes, CrashLoopBackOff, OOMKilled, image pull errors, pods Pending over 5 minutes, failed Jobs', ''],
        ['Workloads', 'Deployments, StatefulSets, DaemonSets, Jobs and CronJobs with their status', 'scale (−/+), rollout restart, delete'],
        ['Pods', 'status, ready containers, restarts, node, IP', 'logs (followed), delete'],
        ['Services', 'Services and Ingresses', 'delete'],
        ['Claims', 'PersistentVolumeClaims', 'delete'],
        ['Events', 'the newest 300', ''],
        ['Custom resources', 'the CRDs; each one\'s objects with its printer columns', 'delete'],
      ],
    },
    {
      kind: 'p',
      text:
        'Every object has a YAML view. Each change asks first, and a refusal is shown as the API gave it, RBAC\'s included.',
    },
    { kind: 'h2', text: 'How it works' },
    {
      kind: 'list',
      items: [
        'The page is plain HTML, CSS and JavaScript built into `sax-k`: no build step and nothing from the internet. It follows the system\'s dark mode and works from the keyboard.',
        'The server keeps a watch on each kind and tells the browser over server-sent events what changed; the page reloads what it shows of it.',
        'The browser never talks to the cluster: the server makes each call with client-go. It sends no CORS headers, a strict Content-Security-Policy, and takes changes only with its own header and from its own origin.',
        'Scripts can use the same JSON API with the token as a bearer token: `curl -H "Authorization: Bearer TOKEN" http://127.0.0.1:PORT/api/overview`.',
      ],
    },
  ],
};
