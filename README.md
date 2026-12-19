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

## What it will never do

- Modify Proxmox VE Perl modules or `pvemanagerlib.js`. The only change to a
  stock file is one block of lines, between markers, in `index.html.tpl`, and
  the uninstaller removes it.
- Reuse VMIDs, or write to `user.cfg`, the vmlist or other Proxmox VE state.

## Licence

AGPL-3.0-or-later, like Proxmox VE. See [LICENSE](LICENSE).

"Proxmox" is a trademark of Proxmox Server Solutions GmbH. This project is not
affiliated with or endorsed by Proxmox Server Solutions GmbH.
