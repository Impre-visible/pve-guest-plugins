// SPDX-License-Identifier: AGPL-3.0-or-later
//
// A stand-in for pveproxy, for the browser test bench only. It serves the
// real Proxmox VE web UI (built from the source repositories) and a small
// simulated API with three users:
//
//   root@pam     every privilege
//   auditor@pve  the PVEAuditor role on /
//   nobody@pve   no privilege at all
//
// Like pveproxy, it accepts the ticket from the PVEAuthCookie cookie or from
// an "Authorization: PVEAuthCookie=..." header, and answers
// /access/permissions, which pve-guest-pluginsd uses.

import fs from 'node:fs';
import https from 'node:https';
import path from 'node:path';

const NODE = 'pve1';
const VERSION = { version: '9.3.1', release: '9.3', repoid: 'bench' };

const ALL_PRIVS = [
    'Datastore.Allocate', 'Datastore.AllocateSpace', 'Datastore.AllocateTemplate', 'Datastore.Audit',
    'Group.Allocate', 'Mapping.Audit', 'Mapping.Modify', 'Mapping.Use', 'Permissions.Modify',
    'Pool.Allocate', 'Pool.Audit', 'Realm.Allocate', 'Realm.AllocateUser', 'SDN.Allocate', 'SDN.Audit',
    'SDN.Use', 'Sys.AccessNetwork', 'Sys.Audit', 'Sys.Console', 'Sys.Incoming', 'Sys.Modify',
    'Sys.PowerMgmt', 'Sys.Syslog', 'User.Modify', 'VM.Allocate', 'VM.Audit', 'VM.Backup',
    'VM.Clone', 'VM.Config.CDROM', 'VM.Config.CPU', 'VM.Config.Cloudinit', 'VM.Config.Disk',
    'VM.Config.HWType', 'VM.Config.Memory', 'VM.Config.Network', 'VM.Config.Options', 'VM.Console',
    'VM.GuestAgent.Audit', 'VM.GuestAgent.FileRead', 'VM.GuestAgent.FileSystemMgmt',
    'VM.GuestAgent.FileWrite', 'VM.GuestAgent.Unrestricted', 'VM.Migrate', 'VM.PowerMgmt',
    'VM.Replicate', 'VM.Snapshot', 'VM.Snapshot.Rollback',
];

export const USERS = {
    'root@pam': ALL_PRIVS,
    'auditor@pve': ['Datastore.Audit', 'Mapping.Audit', 'Pool.Audit', 'SDN.Audit', 'Sys.Audit', 'VM.Audit'],
    'nobody@pve': [],
};

// ticketFor returns a ticket shaped like a real one, including the
// characters (: + / =) that must survive cookie and header encoding.
export function ticketFor(user) {
    return `PVE:${user}:6767C0DE::YmVuY2gtc2lnbmF0dXJl+/=`;
}

function userOfTicket(ticket) {
    let m = /^PVE:([^:]+):[0-9A-F]+::/.exec(ticket || '');
    return m && USERS[m[1]] ? m[1] : null;
}

// Same extraction rule as PVE::APIServer::Formatter::extract_auth_value.
function extract(header, key) {
    if (!header) {
        return null;
    }
    let m = new RegExp(`(?:^|\\s)${key}(?:=| )([^;]*)`).exec(header);
    if (!m) {
        return null;
    }
    try {
        return decodeURIComponent(m[1]);
    } catch (e) {
        return m[1];
    }
}

function authUser(req) {
    let ticket = extract(req.headers.authorization, 'PVEAuthCookie') ?? extract(req.headers.cookie, 'PVEAuthCookie');
    return userOfTicket(ticket);
}

function privsOf(user) {
    return Object.fromEntries(USERS[user].map((p) => [p, 1]));
}

// capsOf mimics the "cap" object of a login answer, grouped as in
// PVE::API2::AccessControl.
function capsOf(user) {
    let groups = { vms: /^VM\./, storage: /^Datastore\./, nodes: /^Sys\./, sdn: /^SDN\./, mapping: /^Mapping\./, access: /^(User|Group|Realm|Permissions)\./, dc: /^(Sys\.Audit|Sys\.Modify|SDN\.|Pool\.)/ };
    let cap = {};
    for (const [g, re] of Object.entries(groups)) {
        cap[g] = Object.fromEntries(USERS[user].filter((p) => re.test(p)).map((p) => [p, 1]));
    }
    return cap;
}

function resourcesFor(user, type) {
    // Like PVE::API2::Cluster resources: nodes are always listed, without
    // their statistics when the user lacks Sys.Audit on them.
    if (USERS[user].length === 0) {
        return type === 'vm' ? [] : [{ id: `node/${NODE}`, type: 'node', node: NODE, status: 'online', level: '' }];
    }
    let all = [
        {
            id: `node/${NODE}`, type: 'node', node: NODE, status: 'online', uptime: 86400,
            cpu: 0.05, maxcpu: 8, mem: 4e9, maxmem: 16e9, disk: 1e10, maxdisk: 1e11, level: '',
        },
        {
            id: 'qemu/100', type: 'qemu', vmid: 100, name: 'vm-demo', node: NODE, status: 'running',
            uptime: 3600, cpu: 0.01, maxcpu: 2, mem: 1e9, maxmem: 2e9, disk: 0, maxdisk: 3e10, template: 0,
        },
        {
            id: 'lxc/101', type: 'lxc', vmid: 101, name: 'ct-demo', node: NODE, status: 'stopped',
            uptime: 0, cpu: 0, maxcpu: 1, mem: 0, maxmem: 5e8, disk: 0, maxdisk: 8e9, template: 0,
        },
        {
            id: `storage/${NODE}/local`, type: 'storage', storage: 'local', node: NODE, status: 'available',
            disk: 2e10, maxdisk: 1e11, content: 'iso,vztmpl,backup', plugintype: 'dir', shared: 0,
        },
    ];
    if (type === 'vm') {
        return all.filter((r) => r.type === 'qemu' || r.type === 'lxc');
    }
    return all;
}

// render implements the little of Template Toolkit index.html.tpl uses.
function render(tpl, vars) {
    let out = '';
    let stack = [];
    let on = () => stack.every((s) => s.on);
    let re = /\[%(-?)\s*(.*?)\s*(-?)%\]/gs;
    let last = 0;
    let m;
    let cond = (expr) => {
        let c = /^(\w+)\s*!=\s*'([^']*)'$/.exec(expr);
        if (c) {
            return String(vars[c[1]]) !== c[2];
        }
        return !!vars[expr];
    };
    while ((m = re.exec(tpl))) {
        let text = tpl.slice(last, m.index);
        if (m[1] === '-') {
            text = text.replace(/\s*$/, '');
        }
        if (on()) {
            out += text;
        }
        last = re.lastIndex;
        let dir = m[2];
        if (dir.startsWith('IF ')) {
            stack.push({ on: cond(dir.slice(3)), taken: false });
            stack[stack.length - 1].taken = stack[stack.length - 1].on;
        } else if (dir === 'ELSE') {
            let s = stack[stack.length - 1];
            s.on = !s.taken;
        } else if (dir === 'END') {
            stack.pop();
        } else if (on()) {
            let [name, filter] = dir.split('.');
            let v = vars[name] ?? '';
            out += filter === 'squote' ? String(v).replace(/'/g, "\\'") : v;
        }
    }
    return out + tpl.slice(last);
}

const MIME = {
    '.js': 'text/javascript; charset=utf-8',
    '.css': 'text/css; charset=utf-8',
    '.png': 'image/png',
    '.gif': 'image/gif',
    '.svg': 'image/svg+xml',
    '.woff': 'font/woff',
    '.woff2': 'font/woff2',
    '.ttf': 'font/ttf',
    '.html': 'text/html; charset=utf-8',
};

export function startFakePveproxy({ port, cert, key, template, staticMap, log = () => {} }) {
    let unknown = new Set();

    function sendFile(res, file) {
        fs.readFile(file, (err, data) => {
            if (err) {
                res.writeHead(404).end('not found');
                return;
            }
            res.writeHead(200, { 'Content-Type': MIME[path.extname(file)] || 'application/octet-stream' });
            res.end(data);
        });
    }

    function staticFile(pathname) {
        for (const [prefix, target] of staticMap) {
            if (pathname === prefix && !prefix.endsWith('/')) {
                return target;
            }
            if (prefix.endsWith('/') && pathname.startsWith(prefix)) {
                let rel = path.normalize(pathname.slice(prefix.length));
                if (rel.startsWith('..')) {
                    return null;
                }
                return path.join(target, rel);
            }
        }
        return null;
    }

    function api(req, res, url, format) {
        let user = authUser(req);
        let send = (status, data) => {
            let body = format === 'extjs' ? { success: status === 200 ? 1 : 0, data } : { data };
            res.writeHead(status, { 'Content-Type': 'application/json;charset=UTF-8' });
            res.end(JSON.stringify(body));
        };
        let p = url.pathname.replace(/^\/api2\/(json|extjs)/, '');

        if (p === '/access/ticket' && req.method === 'POST') {
            let body = '';
            req.on('data', (c) => (body += c));
            req.on('end', () => {
                let params = new URLSearchParams(body);
                let name = params.get('username');
                if (!USERS[name]) {
                    send(401, null);
                    return;
                }
                send(200, {
                    username: name,
                    ticket: ticketFor(name),
                    CSRFPreventionToken: 'bench:csrf',
                    cap: capsOf(name),
                });
            });
            return;
        }
        if (!user) {
            res.writeHead(401, { 'Content-Type': 'application/json' }).end('{"data":null}');
            return;
        }
        switch (p) {
            case '/access/permissions': {
                let q = url.searchParams.get('path');
                let privs = privsOf(user);
                if (q) {
                    send(200, Object.keys(privs).length ? { [q]: privs } : {});
                } else {
                    send(200, Object.keys(privs).length ? { '/': privs } : {});
                }
                return;
            }
            case '/cluster/resources':
                send(200, resourcesFor(user, url.searchParams.get('type')));
                return;
            case '/version':
            case `/nodes/${NODE}/version`:
                send(200, VERSION);
                return;
            case '/access/domains':
                send(200, [
                    { realm: 'pam', type: 'pam', comment: 'Linux PAM' },
                    { realm: 'pve', type: 'pve', comment: 'Proxmox VE' },
                ]);
                return;
            case '/cluster/status':
                send(200, [
                    { type: 'node', id: `node/${NODE}`, name: NODE, online: 1, local: 1, nodeid: 1, ip: '127.0.0.1' },
                ]);
                return;
            case '/cluster/options':
                send(200, { 'allowed-tags': [] });
                return;
            case '/cluster/tasks':
            case '/cluster/log':
            case '/cluster/ha/status/current':
            case '/cluster/backup-info/not-backed-up':
                send(200, []);
                return;
            case `/nodes/${NODE}/subscription`:
                send(200, { status: 'notfound' });
                return;
            default:
                if (!unknown.has(p)) {
                    unknown.add(p);
                    log(`fake-pveproxy: no mock for ${req.method} ${p}`);
                }
                send(200, null);
        }
    }

    let server = https.createServer({ cert: fs.readFileSync(cert), key: fs.readFileSync(key) }, (req, res) => {
        let url = new URL(req.url, `https://${req.headers.host || 'localhost'}`);
        let m = /^\/api2\/(json|extjs)\//.exec(url.pathname);
        if (m) {
            api(req, res, url, m[1]);
            return;
        }
        if (url.pathname === '/') {
            let user = authUser(req);
            let lang = extract(req.headers.cookie, 'PVELangCookie') || 'en';
            let html = render(fs.readFileSync(template, 'utf8'), {
                nodename: NODE,
                lang: /^[a-z_A-Z]+$/.test(lang) ? lang : 'en',
                langfile: 0,
                debug: 0,
                theme: 'crisp',
                version: VERSION.version,
                manager_mtime: '1',
                wtversion: '5.2.24',
                i18n_js_mtime: '1',
                username: user || '',
                token: 'bench:csrf',
                consenttext: '',
                uiversion: `${VERSION.version}-5.2.24`,
                arch: 'amd64',
            });
            res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
            res.end(html);
            return;
        }
        let file = staticFile(url.pathname);
        if (file) {
            sendFile(res, file);
            return;
        }
        // Optional extras PVE references (u2f, qrcode, font-logos): empty.
        if (/\.(js|css)$/.test(url.pathname)) {
            res.writeHead(200, { 'Content-Type': MIME[path.extname(url.pathname)] }).end('');
            return;
        }
        res.writeHead(404).end('not found');
    });

    return new Promise((resolve) => server.listen(port, '127.0.0.1', () => resolve(server)));
}
