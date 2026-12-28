import { Page } from '../types';

export const composeView: Page = {
  slug: 'compose-view',
  title: 'View and net for compose',
  summary: 'Watch a compose project as a sax session with one tab per service, or reach its services by name through sax net.',
  blocks: [
    {
      kind: 'p',
      text:
        'A compose project is several services, each with its own logs and URLs. `sax cmm` can show them the way sax shows dev servers: as a terminal session with one tab per service, or as a [sax net](/guide/vnet-projects) project where every service has its own name in the browser.',
    },
    { kind: 'h2', text: 'The view: a tab per service' },
    {
      kind: 'p',
      text:
        '`sax cmm view` opens a sax session for the project with one tab per service. Each tab prints the service\'s URLs, then follows its logs. Ctrl-C in a tab stops following and leaves you in a shell in the project directory.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up -d
sax cmm view          # open (or update) the view and attach
sax cmm view -d       # open it, stay in this shell`,
    },
    {
      kind: 'p',
      text:
        'Or do both at once: `sax cmm up --view` brings the project up in the background and opens the view. The tabs show the logs, so `up --view` never stays attached itself.',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `sax cmm up --view       # up, then attach to the view
sax cmm up -d --view    # up, open the view, stay here`,
    },
    { kind: 'h3', text: 'How the view behaves' },
    {
      kind: 'list',
      items: [
        'The session is called `cmm-<project>` (`cmm-<machine>-<project>` for a machine other than `default`). Reattach later with `sax -a cmm-<project>`.',
        'Switch tabs with Ctrl+S n / p or 1-9, detach with Ctrl+S d, as in any sax session.',
        'Running `view` again adds tabs for services that are missing and leaves open tabs alone.',
        'It attaches when you run it in a terminal, unless you pass `-d`.',
        'If a session of that name exists and `sax cmm` did not open it, sax refuses rather than touching it.',
        '`sax cmm down` closes the view it opened.',
        'A tab started before the machine is up (a restored session, say) waits and retries until it can reach the engine.',
      ],
    },
    { kind: 'h2', text: 'Net: services by name' },
    {
      kind: 'p',
      text:
        '`sax cmm net` makes the project a sax net project: a router named after the project, one app per service, and a gateway route for each service that publishes a TCP port. Each such service is reachable at:',
    },
    {
      kind: 'code',
      lang: 'text',
      code: 'http://<svc>.<project>.localhost:7480',
    },
    {
      kind: 'code',
      lang: 'bash',
      code: `cd shop
sax cmm up --net             # up, then the sax net project, attached
sax cmm net -d               # the project already runs: add the routes, stay here
curl http://web.shop.localhost:7480/`,
    },
    {
      kind: 'list',
      items: [
        'The route goes to the service\'s **first** published TCP port. A service without one gets no route; sax prints a note naming it.',
        'Names are turned into DNS labels: lower case, `_` and `.` become `-`. A project `my_shop` is `my-shop`.',
        'Inside the router, the other apps reach a service by its name too.',
        'The sax net project has its own tabs, so `--view` and `--net` do not go together.',
        'sax refuses if a sax net router of that name exists and `sax cmm` did not make it for this project. Use another project name with `-p`.',
        '`sax cmm down` brings the router down and removes it; the next `--net` makes it again.',
      ],
    },
    {
      kind: 'p',
      text:
        'The project is always brought up by `sax cmm`, never by the tabs. Variables like `COMPOSE_PROFILES` and `COMPOSE_FILE` from your shell are passed on to the tabs.',
    },
    {
      kind: 'callout',
      tone: 'tip',
      text: 'Each project gets its own router, so two projects (or two copies of one under different `-p` names) each get their own host names. See [Virtual networks](/guide/vnet-overview) and [The gateway](/guide/vnet-gateway).',
    },
  ],
};
