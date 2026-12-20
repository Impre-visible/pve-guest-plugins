# pve-guest-plugins

Add new kinds of "guests" to the Proxmox VE web interface — Docker containers,
Compose stacks, Kubernetes workloads, IPMI servers, UPSes… — through small
plugins, **without patching Proxmox VE**.

> **Status: early prototype (milestone J2, Docker read-only).** Do not install it
> on a production node. Test it in a nested Proxmox VE virtual machine.

## The idea

- Each plugin ships a **declarative manifest** (object kinds, statuses, icons,
  fields, actions, tabs) and a **provider executable** that answers a few
  operations (`describe`, `list`, `get`, `logs`…) with JSON on stdin/stdout.
- A small service, `pve-guest-pluginsd`, runs on every node. It runs the
  providers, checks every request against the user's Proxmox VE permissions
  (through the regular Proxmox VE API) and serves the results.
- A small JavaScript loader, added after `pvemanagerlib.js`, shows the plugin
  objects in the resource tree under their node, with type-specific tabs in the
  right panel. If anything does not match the running Proxmox VE version, the
  loader turns itself off and the stock interface stays untouched.

The feasibility study behind this design (in French) lives in
[`Impre-visible/garm-provider-proxmox`, `RESEARCH.md`](https://github.com/Impre-visible/garm-provider-proxmox/blob/claude/eloquent-hopper-0in07r/RESEARCH.md).

## What works today (J2)

- The Docker plugin lists the containers and Compose stacks of the Docker
  daemon running on the node itself (`/var/run/docker.sock`).
- They appear in the resource tree under their node (server view) or in their
  own groups (folder view), with status icons.
- Each has a Summary tab (status, image, ports, CPU and memory), a Logs tab
  and an Inspect tab (`docker inspect`, environment values redacted).
- Rights come from Proxmox VE: objects need `VM.Audit` on `/nodes/<node>`,
  logs need `VM.Console`. A user without rights sees nothing.
- Read-only: no start, stop or console yet.

## Layout

| path | what |
|------|------|
| `cmd/pve-guest-pluginsd`, `internal/` | the daemon (Go, standard library only) |
| `pkg/provider` | the provider protocol, for plugin authors |
| `plugins/docker` | the Docker plugin: manifest, icons, provider |
| `ui/loader.js` | the browser loader, embedded in the daemon |
| `scripts/pve-guest-plugins-ui` | adds or removes the loader line in `index.html.tpl` |
| `packaging/` | systemd unit, apt hook, `install.sh`, `uninstall.sh` |
| `test/ui` | browser test bench with the real Proxmox VE UI |
| `test/demo` | demo Docker objects used by the tests |
| `docs/test-guide.fr.md` | step-by-step test guide in a nested Proxmox VE (French) |

## Build and install (test node only)

On a Proxmox VE 9.2+ node (Debian 13), as root:

```sh
apt install -y git golang-go make
git clone https://github.com/Impre-visible/pve-guest-plugins.git
cd pve-guest-plugins
make dist
dist/pve-guest-plugins-*/install.sh
```

Then open `https://<node>:8106/` once to accept the certificate (the node's
own), and reload the web interface. `uninstall.sh`, next to `install.sh`,
removes everything.

## Tests

```sh
make test     # Go tests, loader syntax, shell syntax
make bench    # browser test bench, see test/ui/README.md
```

## What it will never do

- Modify Proxmox VE Perl modules or `pvemanagerlib.js`. The only change to a
  stock file is one block of lines, between markers, in `index.html.tpl`, and
  the uninstaller removes it.
- Reuse VMIDs, or write to `user.cfg`, the vmlist or other Proxmox VE state.

## Licence

AGPL-3.0-or-later, like Proxmox VE. See [LICENSE](LICENSE).

"Proxmox" is a trademark of Proxmox Server Solutions GmbH. This project is not
affiliated with or endorsed by Proxmox Server Solutions GmbH.
