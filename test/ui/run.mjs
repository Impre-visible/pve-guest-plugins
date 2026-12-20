// SPDX-License-Identifier: AGPL-3.0-or-later
//
// Browser test bench: the real Proxmox VE web UI, the real
// pve-guest-pluginsd with the real Docker plugin, a fake pveproxy.
// See README.md in this directory.

import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { startFakePveproxy, ticketFor } from './fake-pveproxy.mjs';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright');

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, '../..');
const BUILD = path.join(HERE, 'build');
const ART = path.join(HERE, 'artifacts');

const SRC = process.env.PVE_SRC;
const FA = process.env.FA_DIR;
if (!SRC || !FA) {
    console.error('set PVE_SRC (holding pve-manager, proxmox-widget-toolkit, extjs) and FA_DIR (font-awesome 4.7)');
    process.exit(2);
}
const PVE = path.join(SRC, 'pve-manager');
const PWT = path.join(SRC, 'proxmox-widget-toolkit');
const EXT = path.join(SRC, 'extjs/extjs/build');
const ORIGIN = 'https://127.0.0.1:8006';

// ----------------------------------------------------------------------
// Build
// ----------------------------------------------------------------------

function jsList(makefile) {
    let text = fs.readFileSync(makefile, 'utf8');
    let m = /^JSSRC=([\s\S]*?)(?:\n\s*\n)/m.exec(text);
    if (!m) {
        throw new Error(`no JSSRC in ${makefile}`);
    }
    return m[1].split(/\s+/).filter((t) => t.endsWith('.js'));
}

function concat(dir, files, head = '') {
    return head + files.map((f) => fs.readFileSync(path.join(dir, f), 'utf8')).join('\n');
}

function build() {
    fs.rmSync(BUILD, { recursive: true, force: true });
    fs.mkdirSync(path.join(BUILD, 'www'), { recursive: true });
    fs.mkdirSync(ART, { recursive: true });

    // Same recipes as the two Makefiles; marked.js and the online help
    // index are stubbed.
    let pwtDir = path.join(PWT, 'src');
    fs.writeFileSync(
        path.join(BUILD, 'www/proxmoxlib.js'),
        concat(pwtDir, jsList(path.join(pwtDir, 'Makefile'))) +
            '\nvar marked = { parse: (s) => s, setOptions: () => {}, use: () => {} };\n',
    );
    let mgrDir = path.join(PVE, 'www/manager6');
    fs.writeFileSync(
        path.join(BUILD, 'www/pvemanagerlib.js'),
        concat(mgrDir, jsList(path.join(mgrDir, 'Makefile')), 'const proxmoxOnlineHelpInfo = {};\n'),
    );

    // The real template, changed by the real install helper.
    let tpl = path.join(BUILD, 'index.html.tpl');
    fs.copyFileSync(path.join(PVE, 'www/index.html.tpl'), tpl);
    execFileSync(path.join(ROOT, 'scripts/pve-guest-plugins-ui'), ['enable'], {
        env: { ...process.env, PGP_TEMPLATE: tpl },
        stdio: 'inherit',
    });

    let tls = path.join(BUILD, 'tls');
    fs.mkdirSync(tls);
    execFileSync('openssl', [
        'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:P-256', '-nodes', '-days', '2',
        '-subj', '/CN=pve.test', '-addext', 'subjectAltName=DNS:pve.test,IP:127.0.0.1',
        '-keyout', path.join(tls, 'key.pem'), '-out', path.join(tls, 'cert.pem'),
    ], { stdio: 'ignore' });

    let bin = path.join(BUILD, 'bin');
    execFileSync('go', ['build', '-o', path.join(bin, 'pve-guest-pluginsd'), './cmd/pve-guest-pluginsd'], {
        cwd: ROOT,
        stdio: 'inherit',
    });
    let docker = path.join(BUILD, 'plugins/docker');
    fs.mkdirSync(path.join(docker, 'icons'), { recursive: true });
    execFileSync('go', ['build', '-o', path.join(docker, 'provider'), './plugins/docker/provider'], {
        cwd: ROOT,
        stdio: 'inherit',
    });
    fs.copyFileSync(path.join(ROOT, 'plugins/docker/manifest.json'), path.join(docker, 'manifest.json'));
    for (const f of fs.readdirSync(path.join(ROOT, 'plugins/docker/icons'))) {
        fs.copyFileSync(path.join(ROOT, 'plugins/docker/icons', f), path.join(docker, 'icons', f));
    }
    fs.cpSync(path.join(HERE, 'evil-plugin'), path.join(BUILD, 'plugins/evil'), { recursive: true });
    fs.chmodSync(path.join(BUILD, 'plugins/evil/provider'), 0o755);
    return { tpl, cert: path.join(tls, 'cert.pem'), key: path.join(tls, 'key.pem'), bin };
}

// ----------------------------------------------------------------------
// Processes
// ----------------------------------------------------------------------

let daemon = null;

async function startDaemon(b) {
    let log = fs.openSync(path.join(ART, 'daemon.log'), 'a');
    daemon = spawn(
        path.join(b.bin, 'pve-guest-pluginsd'),
        [
            '-listen', '127.0.0.1:8106',
            '-plugins', path.join(BUILD, 'plugins'),
            '-pveproxy', 'https://127.0.0.1:8006',
            '-node', 'pve1',
            '-cert', b.cert,
            '-key', b.key,
            '-pveproxy-cert', b.cert,
            '-debug',
        ],
        { stdio: ['ignore', log, log] },
    );
    for (let i = 0; i < 50; i++) {
        try {
            execFileSync(
                'curl',
                ['-sfk', '--noproxy', '*', '--max-time', '2', 'https://127.0.0.1:8106/api/v1/info'],
                { stdio: 'ignore', timeout: 5000 },
            );
            return;
        } catch (e) {
            await new Promise((r) => setTimeout(r, 200));
        }
    }
    throw new Error('daemon did not start, see artifacts/daemon.log');
}

function stopDaemon() {
    if (daemon) {
        daemon.kill('SIGTERM');
        daemon = null;
    }
}

// ----------------------------------------------------------------------
// Checks
// ----------------------------------------------------------------------

const results = [];
function check(name, ok, detail = '') {
    results.push({ name, ok: !!ok, detail });
    console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${detail ? '  -- ' + detail : ''}`);
}

let browser;
let allConsole = [];

async function openAs(user, { lang = 'en', storage = {} } = {}) {
    let ctx = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1400, height: 820 } });
    await ctx.addCookies([
        // Ext.util.Cookies stores values with escape().
        { name: 'PVEAuthCookie', value: escape(ticketFor(user)), url: ORIGIN, secure: true, sameSite: 'Lax' },
        { name: 'PVELangCookie', value: lang, url: ORIGIN },
    ]);
    await ctx.addInitScript((s) => {
        for (const [k, v] of Object.entries(s)) {
            localStorage.setItem(k, v);
        }
    }, storage);
    let page = await ctx.newPage();
    let errors = [];
    let consoleLines = [];
    page.on('pageerror', (e) => errors.push(String(e)));
    page.on('console', (m) => consoleLines.push(`${m.type()}: ${m.text()}`));
    page.on('requestfailed', (r) => consoleLines.push(`requestfailed: ${r.url()} ${r.failure()?.errorText}`));
    allConsole.push(consoleLines);
    await page.goto(ORIGIN + '/');
    await page.waitForFunction(
        () =>
            window.Ext &&
            Ext.ComponentQuery.query('pveResourceTree').length > 0 &&
            PVE.data.ResourceStore.isLoaded() &&
            PVE.data.ResourceStore.getCount() >= 0,
        null,
        { timeout: 30000 },
    );
    return { ctx, page, errors, consoleLines };
}

// treeNodes lists every node of the resource tree with its position.
const treeNodes = (page) =>
    page.evaluate(() => {
        let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
        let out = [];
        tree.getRootNode().cascadeBy((n) => {
            out.push({
                id: n.data.id,
                type: n.data.type,
                text: n.data.text,
                name: n.data.name,
                parent: n.parentNode ? n.parentNode.data.id : null,
                index: n.parentNode ? n.parentNode.indexOf(n) : 0,
                iconCls: n.data.iconCls || '',
                tip: n.data.type ? tree.getToolTip(Object.assign({}, n.data)) : '',
            });
        });
        return out;
    });

const waitForPgp = (page, min = 1, timeout = 25000) =>
    page.waitForFunction(
        (min) => {
            let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
            let n = 0;
            tree.getRootNode().cascadeBy((x) => {
                if (String(x.data.type).startsWith('pgp-')) {
                    n++;
                }
            });
            return n >= min;
        },
        min,
        { timeout },
    );

async function select(page, id) {
    await page.evaluate((id) => {
        let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
        tree.getRootNode().findChild('id', 'node/pve1', true)?.expand();
        Ext.ComponentQuery.query('pveStdWorkspace')[0].selectById(id);
    }, id);
    await page.waitForFunction(
        (id) => {
            let p = Ext.ComponentQuery.query('pgpPanelConfig')[0];
            return p && p.pveSelNode.data.id === id && p.rendered;
        },
        id,
        { timeout: 10000 },
    );
}

const panelInfo = (page) =>
    page.evaluate(() => {
        let p = Ext.ComponentQuery.query('pgpPanelConfig')[0];
        return {
            title: p.down('#toolbar').items.getAt(0).el.dom.innerHTML,
            tabs: p.store.getRoot().childNodes.map((n) => n.data.text),
            tabIds: p.store.getRoot().childNodes.map((n) => n.data.id),
        };
    });

async function showTab(page, id) {
    await page.evaluate((id) => Ext.ComponentQuery.query('pgpPanelConfig')[0].selectById(id), id);
}

const idOf = (nodes, type, name) => (nodes.find((n) => n.type === type && n.name === name) || {}).id;

// ----------------------------------------------------------------------
// Scenarios
// ----------------------------------------------------------------------

async function rootScenario() {
    let { ctx, page, errors, consoleLines } = await openAs('root@pam');
    await waitForPgp(page, 6);
    let status = await page.evaluate(() => window.PVEGuestPlugins && PVEGuestPlugins.status);
    check('root: loader active', status === 'active', status);

    let nodes = await treeNodes(page);
    let under = nodes.filter((n) => n.parent === 'node/pve1').sort((a, b) => a.index - b.index);
    let names = (type) => under.filter((n) => n.type === type).map((n) => n.name);
    check('root: stack "demo" under node pve1', names('pgp-docker-stack').includes('demo'), names('pgp-docker-stack').join(','));
    let wanted = ['created-only', 'demo-oneshot-1', 'demo-web-1', 'demo-worker-1', 'solo-tty'];
    check(
        'root: all containers under pve1, sorted by name',
        JSON.stringify(names('pgp-docker-container')) === JSON.stringify(wanted),
        names('pgp-docker-container').join(','),
    );
    let order = under.map((n) => n.type);
    let expected = ['lxc', 'qemu', 'pgp-docker-stack', 'pgp-docker-container', 'pgp-evil-thing', 'storage'];
    let compact = order.filter((t, i) => i === 0 || order[i - 1] !== t);
    check('root: type order in the tree', JSON.stringify(compact) === JSON.stringify(expected), compact.join(' > '));
    let web = under.find((n) => n.name === 'demo-web-1');
    check(
        'root: running container icon classes',
        /fa-cube/.test(web.iconCls) && /pgp-icon-docker-container/.test(web.iconCls) && /\brunning\b/.test(web.iconCls),
        web.iconCls,
    );
    let exited = under.find((n) => n.name === 'demo-oneshot-1');
    check('root: exited container shows as stopped', /\bstopped\b/.test(exited.iconCls), exited.iconCls);
    check('root: tooltip shows the status label', /running/.test(web.tip || ''), web.tip);

    let iconState = await page.evaluate(() => {
        let el = document.querySelector('.pgp-icon-docker-container');
        if (!el) {
            return 'no element';
        }
        let st = getComputedStyle(el, '::before');
        return `${st.content} | ${st.maskImage || st.webkitMaskImage}`;
    });
    check('root: SVG icon mask from the daemon', /8106\/api\/v1\/icons\/docker\/container\.svg/.test(iconState), iconState);

    await page.evaluate(() => Ext.ComponentQuery.query('pveResourceTree')[0].getRootNode().findChild('id', 'node/pve1', true).expand());
    await page.waitForTimeout(500);
    await page.screenshot({ path: path.join(ART, '01-tree-root.png') });

    // Container panel
    await select(page, web.id);
    let info = await panelInfo(page);
    check('root: container panel title', /Docker container demo-web-1 on node 'pve1'/.test(info.title), info.title);
    check('root: container tabs', JSON.stringify(info.tabs) === JSON.stringify(['Summary', 'Logs', 'Inspect']), info.tabs.join(','));
    await page.waitForFunction(
        () => {
            let t = Ext.ComponentQuery.query('pgpSummaryTab')[0];
            if (!t) {
                return false;
            }
            let rows = t.down('#props').getStore().getRange().map((r) => r.get('k') + '=' + r.get('v'));
            let w = t.query('pmxInfoWidget')[0];
            return rows.some((r) => r.startsWith('Image=busybox')) && w && /%/.test(w.lastText || '');
        },
        null,
        { timeout: 15000 },
    );
    let summary = await page.evaluate(() => {
        let t = Ext.ComponentQuery.query('pgpSummaryTab')[0];
        return {
            rows: t.down('#props').getStore().getRange().map((r) => r.get('k') + '=' + r.get('v')),
            metrics: t.query('pmxInfoWidget').map((w) => w.lastText),
        };
    });
    check(
        'root: summary rows',
        summary.rows.includes('Status=running') && summary.rows.includes('Stack=demo') && summary.rows.some((r) => r.startsWith('Uptime=')),
        summary.rows.join(' | '),
    );
    check('root: summary metrics', summary.metrics.length === 2 && / \/ /.test(summary.metrics[1]), summary.metrics.join(' | '));
    await page.screenshot({ path: path.join(ART, '02-container-summary.png') });

    await showTab(page, 'pgp-logs');
    await page.waitForFunction(() => /not bold/.test(document.querySelector('.pgp-log')?.textContent || ''), null, {
        timeout: 15000,
    });
    let logs = await page.evaluate(() => {
        let el = document.querySelector('.pgp-log');
        return { text: el.textContent, tags: el.querySelectorAll('b').length, stderr: el.querySelectorAll('.pgp-stderr').length };
    });
    check('root: log lines shown as text, not HTML', /<b>not bold<\/b>/.test(logs.text) && logs.tags === 0, `b elements: ${logs.tags}`);
    check('root: stderr lines marked', logs.stderr > 0, `stderr lines: ${logs.stderr}`);
    await page.screenshot({ path: path.join(ART, '03-container-logs.png') });

    await showTab(page, 'pgp-inspect');
    await page.waitForFunction(() => /"Env"/.test(document.querySelector('.pgp-json')?.textContent || ''), null, {
        timeout: 15000,
    });
    let json = await page.evaluate(() => document.querySelector('.pgp-json').textContent);
    let envLines = json.split('\n').filter((l) => /=/.test(l) && /"[A-Z_]+=/.test(l));
    check(
        'root: inspect shows Env names only',
        envLines.length > 0 && envLines.every((l) => /=<redacted>"/.test(l)),
        envLines.slice(0, 3).join(' ').trim(),
    );
    await page.screenshot({ path: path.join(ART, '04-container-inspect.png') });
    let worker = await page.evaluate(async (id) => {
        let t = Ext.util.Cookies.get('PVEAuthCookie');
        let o = PVE.data.ResourceStore.getById(id).get('pgp');
        let r = await fetch(`https://${location.hostname}:8106/api/v1/nodes/pve1/objects/docker/local/container/${o.objectId}`, {
            headers: { Authorization: 'PVEAuthCookie=' + encodeURIComponent(t) },
        });
        return JSON.stringify((await r.json()).raw.Config.Env);
    }, idOf(nodes, 'pgp-docker-container', 'demo-worker-1'));
    check('root: secret env values never leave the node', /DEMO_PASSWORD=<redacted>/.test(worker) && !/s3cret/.test(worker), worker);

    // Stack panel
    let stackId = idOf(nodes, 'pgp-docker-stack', 'demo');
    await select(page, stackId);
    await showTab(page, 'pgp-summary');
    await page.waitForFunction(
        () =>
            Ext.ComponentQuery.query('pgpSummaryTab')[0]
                ?.down('#props')
                .getStore()
                .getRange()
                .some((r) => r.get('k') === 'Running containers'),
        null,
        { timeout: 10000 },
    );
    let stackRows = await page.evaluate(() =>
        Ext.ComponentQuery.query('pgpSummaryTab')[0].down('#props').getStore().getRange().map((r) => r.get('k') + '=' + r.get('v')),
    );
    check('root: stack summary', stackRows.includes('Running containers=2/3') && stackRows.includes('Status=partly running'), stackRows.join(' | '));
    await showTab(page, 'pgp-logs');
    await page.waitForFunction(() => document.querySelectorAll('.pgp-log .pgp-src').length > 0, null, { timeout: 15000 });
    let srcs = await page.evaluate(() => [...new Set([...document.querySelectorAll('.pgp-log .pgp-src')].map((e) => e.textContent))]);
    // The merged view keeps the newest lines of the whole stack, so a chatty
    // service can hide the others: only check that lines carry a service.
    check(
        'root: stack log lines labelled by service',
        srcs.length > 0 && srcs.every((x) => ['web', 'worker', 'oneshot'].includes(x)),
        srcs.join(','),
    );
    await page.screenshot({ path: path.join(ART, '05-stack-logs.png') });

    // Hostile plugin
    let t1 = nodes.find((n) => n.type === 'pgp-evil-thing' && n.id.endsWith('/t1'));
    let t2 = nodes.find((n) => n.type === 'pgp-evil-thing' && n.id.endsWith('/t2'));
    check('escaping: tree text is encoded', t1 && /^&lt;img/.test(t1.text), t1 && t1.text);
    check('escaping: unknown status label is encoded in the tooltip', t2 && /&lt;i&gt;weird/.test(t2.tip || ''), t2 && t2.tip);
    check('escaping: unknown status shows the unknown overlay', t2 && /\bunknown\b/.test(t2.iconCls), t2 && t2.iconCls);
    await select(page, t1.id);
    await page.waitForTimeout(1500);
    for (const tab of ['pgp-logs', 'pgp-raw', 'pgp-later']) {
        await showTab(page, tab);
        await page.waitForTimeout(1200);
    }
    let evil = await page.evaluate(() => ({
        xss: window.__xss,
        imgs: document.querySelectorAll('img[src="x"]').length,
        unsupported: document.querySelector('.pgp-empty')?.textContent || '',
        tabs: Ext.ComponentQuery.query('pgpPanelConfig')[0].store.getRoot().childNodes.map((n) => n.data.text),
    }));
    check('escaping: no injected element ran or exists', evil.xss === undefined && evil.imgs === 0, `__xss=${evil.xss} imgs=${evil.imgs}`);
    check('escaping: unsupported tab kind shows a notice', /not supported/.test(evil.unsupported), evil.unsupported);
    await page.screenshot({ path: path.join(ART, '06-escaping-plugin.png') });

    // Datacenter > Search lists the tree's records in a grid. Its Name
    // column (hidden by default) has no renderer, so the toolkit's column
    // override (Proxmox.grid.column.Column, renderer: Ext.htmlEncode)
    // encodes it: the record must hold the raw name, not an encoded one.
    await page.evaluate(() => Ext.ComponentQuery.query('pveStdWorkspace')[0].selectById('root'));
    // PVE.dc.Config's xtype has dots, which a ComponentQuery selector cannot name.
    await page.waitForFunction(
        () => Ext.ComponentManager.getAll().some((c) => c.$className === 'PVE.dc.Config' && c.rendered),
        null,
        { timeout: 10000 },
    );
    let search = await page.evaluate(async () => {
        Ext.ComponentManager.getAll().find((c) => c.$className === 'PVE.dc.Config').selectById('search');
        await new Promise((r) => setTimeout(r, 1000));
        let grid = Ext.ComponentQuery.query('pveResourceGrid')[0];
        if (!grid) {
            return { grid: false };
        }
        grid.getColumns().forEach((c) => ['id', 'name'].includes(c.dataIndex) && c.show());
        grid.getView().refresh();
        await new Promise((r) => setTimeout(r, 300));
        let rows = grid.getStore().getRange().filter((r) => String(r.get('type')).startsWith('pgp-'));
        let t1 = rows.find((r) => r.get('id').endsWith('/t1'));
        let nameCol = grid.getColumns().find((c) => c.dataIndex === 'name');
        let cell = t1 && nameCol && grid.getView().getCell(t1, nameCol);
        return {
            grid: true,
            rows: rows.length,
            visible: grid.getVisibleColumns().map((c) => c.dataIndex).join(','),
            nameText: cell ? (cell.dom || cell).textContent : null,
            xss: window.__xss,
            imgs: document.querySelectorAll('img[src="x"]').length,
        };
    });
    check(
        'escaping: Datacenter Search grid shows plugin names as plain text',
        search.grid &&
            search.rows > 0 &&
            search.xss === undefined &&
            search.imgs === 0 &&
            /^<img src=x/.test(search.nameText || ''),
        JSON.stringify(search),
    );
    await page.screenshot({ path: path.join(ART, '06b-datacenter-search.png') });

    // The model proxy other stores use must not carry plugin objects.
    let isolation = await page.evaluate(
        () =>
            new Promise((resolve) => {
                let model = Ext.ClassManager.get('PVEResources');
                let separate = PVE.data.ResourceStore.getProxy() !== model.getProxy();
                let s = Ext.create('Ext.data.Store', { model: 'PVEResources' });
                s.load({ callback: (recs) => resolve({ separate, types: [...new Set(recs.map((r) => r.get('type')))] }) });
            }),
    );
    check(
        'isolation: VM selector stores never see plugin objects',
        isolation.separate && !isolation.types.some((t) => t.startsWith('pgp-')),
        `own proxy: ${isolation.separate}; types: ${isolation.types.join(',')}`,
    );

    // Folder view
    await page.evaluate(() => {
        let sel = Ext.ComponentQuery.query('pveViewSelector')[0];
        sel.applyState({ value: 'folder' }, true);
    });
    await page.waitForTimeout(1500);
    let folders = await page.evaluate(() => {
        let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
        return tree.getRootNode().childNodes.map((n) => n.data.text);
    });
    check('folder view: one group per plugin type', folders.includes('Docker containers') && folders.includes('Compose stacks'), folders.join(' | '));
    await page.screenshot({ path: path.join(ART, '07-folder-view.png') });
    await page.evaluate(() => Ext.ComponentQuery.query('pveViewSelector')[0].applyState({ value: 'server' }, true));

    // Turn the loader off at run time: objects go, hooks are restored.
    await page.evaluate(() => PVEGuestPlugins.disable());
    await page.waitForFunction(
        () => {
            let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
            let n = 0;
            tree.getRootNode().cascadeBy((x) => {
                if (String(x.data.type).startsWith('pgp-')) {
                    n++;
                }
            });
            return n === 0;
        },
        null,
        { timeout: 15000 },
    );
    let restored = await page.evaluate(() => ({
        order: PVE.tree.ResourceTree.prototype.getTypeOrder.toString().includes('lxc'),
        defaults: Object.keys(PVE.tree.ResourceTree.typeDefaults).filter((k) => k.startsWith('pgp-')).length,
        status: PVEGuestPlugins.status,
    }));
    check('disable(): objects removed and hooks restored', restored.order && restored.defaults === 0 && restored.status === 'off', JSON.stringify(restored));

    check('root: no page errors', errors.length === 0, errors.join(' | '));
    await ctx.close();
}

async function auditorScenario() {
    let { ctx, page, errors } = await openAs('auditor@pve');
    await waitForPgp(page, 6);
    let nodes = await treeNodes(page);
    let web = idOf(nodes, 'pgp-docker-container', 'demo-web-1');
    check('auditor: sees the Docker objects', !!web);
    await select(page, web);
    let info = await panelInfo(page);
    check('auditor: no Logs tab without VM.Console', JSON.stringify(info.tabs) === JSON.stringify(['Summary', 'Inspect']), info.tabs.join(','));
    await page.screenshot({ path: path.join(ART, '08-auditor.png') });
    // Ask the daemon directly, bypassing the hidden tab.
    let direct = await page.evaluate(async () => {
        let t = Ext.util.Cookies.get('PVEAuthCookie');
        let o = Ext.ComponentQuery.query('pgpPanelConfig')[0].pveSelNode.data.pgp;
        let r = await fetch(`https://${location.hostname}:8106/api/v1/nodes/pve1/objects/docker/local/container/${o.objectId}/logs`, {
            headers: { Authorization: 'PVEAuthCookie=' + encodeURIComponent(t) },
        });
        return r.status;
    });
    check('auditor: daemon refuses logs (403)', direct === 403, `HTTP ${direct}`);
    check('auditor: no page errors', errors.length === 0, errors.join(' | '));
    await ctx.close();
}

async function nobodyScenario() {
    let { ctx, page, errors } = await openAs('nobody@pve');
    await page.waitForFunction(() => PVEGuestPlugins.status === 'active', null, { timeout: 15000 });
    await page.waitForTimeout(9000); // two daemon polls and store loads
    let nodes = await treeNodes(page);
    let pgp = nodes.filter((n) => String(n.type).startsWith('pgp-'));
    // PVE lists nodes to everyone, so only the daemon's check hides objects.
    check('nobody: sees the node, as in PVE', nodes.some((n) => n.id === 'node/pve1'), '');
    check('nobody: sees no plugin object', pgp.length === 0, `${pgp.length} objects`);
    let direct = await page.evaluate(async () => {
        let t = Ext.util.Cookies.get('PVEAuthCookie');
        let r = await fetch(`https://${location.hostname}:8106/api/v1/resources`, { headers: { Authorization: 'PVEAuthCookie=' + encodeURIComponent(t) } });
        return (await r.json()).data.length;
    });
    check('nobody: daemon returns an empty list', direct === 0, `${direct} objects`);
    check('nobody: no page errors', errors.length === 0, errors.join(' | '));
    await ctx.close();
}

async function frenchScenario() {
    let { ctx, page } = await openAs('root@pam', { lang: 'fr' });
    await waitForPgp(page, 6);
    let nodes = await treeNodes(page);
    await select(page, idOf(nodes, 'pgp-docker-container', 'demo-web-1'));
    let info = await panelInfo(page);
    check('fr: titles from the manifest', /Conteneur Docker demo-web-1 sur le nœud 'pve1'/.test(info.title) && info.tabs[1] === 'Journaux', `${info.title} / ${info.tabs.join(',')}`);
    await page.screenshot({ path: path.join(ART, '09-french.png') });
    await ctx.close();
}

async function brokenHookScenario() {
    let { ctx, page, errors, consoleLines } = await openAs('root@pam', {
        storage: { 'pve-guest-plugins.break-hook': 'getTypeOrder' },
    });
    await page.waitForTimeout(7000);
    let st = await page.evaluate(() => ({
        status: PVEGuestPlugins.status,
        reason: PVEGuestPlugins.reason,
        wrapped: !PVE.tree.ResourceTree.prototype.getTypeOrder.toString().includes("case 'lxc'"),
        proxyIsModel: PVE.data.ResourceStore.getProxy() === Ext.ClassManager.get('PVEResources').getProxy(),
    }));
    let nodes = await treeNodes(page);
    check(
        'broken hook: loader off, stock code untouched',
        st.status === 'off' && /getTypeOrder/.test(st.reason) && !st.wrapped && st.proxyIsModel,
        JSON.stringify(st),
    );
    check(
        'broken hook: stock tree still works',
        nodes.some((n) => n.id === 'qemu/100') && !nodes.some((n) => String(n.type).startsWith('pgp-')),
        `${nodes.length} nodes`,
    );
    check('broken hook: warning in the console', consoleLines.some((l) => /not enabled/.test(l)), '');
    check('broken hook: no page errors', errors.length === 0, errors.join(' | '));
    await page.screenshot({ path: path.join(ART, '10-broken-hook.png') });
    await ctx.close();
}

async function daemonDownScenario() {
    stopDaemon();
    await new Promise((r) => setTimeout(r, 500));
    let { ctx, page, errors } = await openAs('root@pam');
    await page.waitForTimeout(5000);
    let st = await page.evaluate(() => typeof window.PVEGuestPlugins);
    let nodes = await treeNodes(page);
    check('daemon down: loader absent, stock tree works', st === 'undefined' && nodes.some((n) => n.id === 'qemu/100'), `PVEGuestPlugins: ${st}`);
    check('daemon down: no page errors', errors.length === 0, errors.join(' | '));
    await page.screenshot({ path: path.join(ART, '11-daemon-down.png') });
    await ctx.close();
}

// ----------------------------------------------------------------------

async function main() {
    let b = build();
    let pveproxy = await startFakePveproxy({
        port: 8006,
        cert: b.cert,
        key: b.key,
        template: b.tpl,
        log: (s) => console.log(s),
        staticMap: [
            ['/proxmoxlib.js', path.join(BUILD, 'www/proxmoxlib.js')],
            ['/pve2/js/pvemanagerlib.js', path.join(BUILD, 'www/pvemanagerlib.js')],
            ['/pve2/ext6/ext-all.js', path.join(EXT, 'ext-all.js')],
            ['/pve2/ext6/charts.js', path.join(EXT, 'packages/charts/classic/charts.js')],
            ['/pve2/ext6/theme-crisp/', path.join(EXT, 'classic/theme-crisp')],
            ['/pve2/ext6/crisp/', path.join(EXT, 'packages/charts/classic/crisp')],
            ['/pve2/ext6/locale/', path.join(EXT, 'classic/locale')],
            ['/pve2/css/', path.join(PVE, 'www/css')],
            ['/pve2/images/', path.join(PVE, 'www/images')],
            ['/pve2/fa/', FA],
            ['/pwt/css/', path.join(PWT, 'src/css')],
            ['/pwt/images/', path.join(PWT, 'src/images')],
        ],
    });
    try {
        await startDaemon(b);
        browser = await chromium.launch({ args: ['--no-proxy-server'] });
        for (const s of [rootScenario, auditorScenario, nobodyScenario, frenchScenario, brokenHookScenario, daemonDownScenario]) {
            allConsole = [];
            try {
                await s();
            } catch (e) {
                check(`${s.name} completed`, false, String(e).split('\n')[0]);
            }
            fs.writeFileSync(path.join(ART, `console-${s.name}.log`), allConsole.map((l) => l.join('\n')).join('\n----\n'));
        }
    } finally {
        stopDaemon();
        if (browser) {
            await browser.close();
        }
        pveproxy.close();
    }
    let failed = results.filter((r) => !r.ok);
    fs.writeFileSync(path.join(ART, 'results.json'), JSON.stringify(results, null, 2));
    console.log(`\n${results.length - failed.length}/${results.length} checks passed`);
    process.exit(failed.length ? 1 : 0);
}

main().catch((e) => {
    console.error(e);
    stopDaemon();
    process.exit(1);
});
