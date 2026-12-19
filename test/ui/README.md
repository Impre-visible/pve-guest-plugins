# Browser test bench

Runs the real Proxmox VE web UI in Chromium with the loader, the real
`pve-guest-pluginsd` and the real Docker plugin, against a local Docker
daemon. Only pveproxy is faked (`fake-pveproxy.mjs`): it serves the UI files
built from the Proxmox source repositories and simulates the API calls the
UI makes at start-up, for three users:

| user          | rights                     |
|---------------|----------------------------|
| `root@pam`    | every privilege            |
| `auditor@pve` | the PVEAuditor role on `/` |
| `nobody@pve`  | none                       |

It also answers `/access/permissions`, which the daemon asks to check rights.

The template is the real `www/index.html.tpl`, changed by the real
`scripts/pve-guest-plugins-ui enable`.

## What it checks

- the tree: Docker stacks and containers under the node, after the guests,
  sorted by name, with their icon and status overlay;
- the panels: titles, tabs, summary rows and metrics, logs, inspect
  (environment values redacted);
- rights: an auditor has no Logs tab and the daemon refuses its log request;
  a user without rights sees no object;
- escaping: `evil-plugin/` returns HTML in every string a plugin or provider
  controls; nothing may be interpreted;
- isolation: stores that share the resource model (bulk start/stop selector,
  HA editors) never see plugin objects;
- fail-closed: with a hook reported missing, or with the daemon stopped, the
  stock UI works and nothing is patched; `PVEGuestPlugins.disable()` removes
  the objects and restores the hooks.

## Running it

Needs Go, Node 22 with Playwright and Chromium, `openssl`, `curl`, a Docker
daemon with some containers, and free ports 8006 and 8106 on 127.0.0.1.

```sh
git clone https://git.proxmox.com/git/pve-manager.git          src/pve-manager
git clone https://git.proxmox.com/git/proxmox-widget-toolkit.git src/proxmox-widget-toolkit
git clone https://git.proxmox.com/git/extjs.git                src/extjs
npm pack font-awesome@4.7.0 && tar -xzf font-awesome-4.7.0.tgz   # gives package/

PVE_SRC=$PWD/src FA_DIR=$PWD/package node test/ui/run.mjs
```

The Docker checks expect the objects `test/demo/demo.sh up` creates: the
Compose project `demo` (services `web`, `worker`, `oneshot`) and the
containers `solo-tty` and `created-only`.

Screenshots, the daemon log, the browser console of each scenario and
`results.json` go to `test/ui/artifacts/`.
