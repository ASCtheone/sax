import { agentImages } from './pages/agent-images';
import { architecture } from './pages/architecture';
import { backupsRestore } from './pages/backups-restore';
import { cliReference } from './pages/cli-reference';
import { clusterDashboard } from './pages/cluster-dashboard';
import { compose } from './pages/compose';
import { composeRollout } from './pages/compose-rollout';
import { composeCluster } from './pages/compose-cluster';
import { composeView } from './pages/compose-view';
import { configuration } from './pages/configuration';
import { containerEngine } from './pages/container-engine';
import { dockerCli } from './pages/docker-cli';
import { installation } from './pages/installation';
import { introduction } from './pages/introduction';
import { keybindings } from './pages/keybindings';
import { mcpServer } from './pages/mcp-server';
import { modules } from './pages/modules';
import { monitoring } from './pages/monitoring';
import { nxAndCuc } from './pages/nx-and-cuc';
import { quickStart } from './pages/quick-start';
import { runInProduction } from './pages/run-in-production';
import { sandboxes } from './pages/sandboxes';
import { saxvm } from './pages/saxvm';
import { scripting } from './pages/scripting';
import { sessions } from './pages/sessions';
import { troubleshooting } from './pages/troubleshooting';
import { vnetGateway } from './pages/vnet-gateway';
import { vnetOverview } from './pages/vnet-overview';
import { vnetProjects } from './pages/vnet-projects';
import { volumes } from './pages/volumes';
import { Registry } from './registry';
import { NavGroup } from './types';

/** The guide's sidebar, in reading order. */
export const NAV: readonly NavGroup[] = [
  { title: 'Getting started', pages: [introduction, installation, quickStart, modules] },
  { title: 'Terminal', pages: [sessions, keybindings, configuration, scripting, nxAndCuc] },
  { title: 'Virtual networks', pages: [vnetOverview, vnetProjects, vnetGateway] },
  { title: 'Containers', pages: [containerEngine, dockerCli, volumes] },
  { title: 'Compose', pages: [compose, composeRollout, composeView, composeCluster] },
  { title: 'Production', pages: [runInProduction, monitoring, clusterDashboard, backupsRestore] },
  { title: 'Isolation', pages: [sandboxes, agentImages, saxvm] },
  { title: 'AI agents', pages: [mcpServer] },
  { title: 'Reference', pages: [cliReference, architecture, troubleshooting] },
];

export const GUIDE = new Registry(NAV);
