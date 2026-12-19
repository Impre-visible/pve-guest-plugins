// SPDX-License-Identifier: AGPL-3.0-or-later
/*
 * pve-guest-plugins loader.
 *
 * Served by pve-guest-pluginsd and included by one marked line in the
 * Proxmox VE index template. It adds the object types declared by plugin
 * manifests to the resource tree and gives them a generic config panel.
 *
 * Rules this file follows:
 *  - Fail closed. If the UI version or any hook it relies on is not what it
 *    expects, it changes nothing and the stock UI keeps working.
 *  - Every override can be turned off at run time, and falls back to the
 *    original code if it throws.
 *  - Nothing coming from a plugin or a provider reaches the DOM unencoded.
 *  - It talks only to the daemon that served it, with the PVE ticket in the
 *    Authorization header; the daemon checks it against pveproxy.
 *
 * Debug switches (browser console, then reload the page):
 *   localStorage.setItem('pve-guest-plugins.disabled', '1')      loader off
 *   localStorage.setItem('pve-guest-plugins.break-hook', 'getTypeOrder')
 *       pretend a hook is missing, to check that the loader turns itself off
 *   localStorage.removeItem('pve-guest-plugins.break-hook')       undo
 *   PVEGuestPlugins.status, PVEGuestPlugins.reason                current state
 */
(function () {
    'use strict';

    const TAG = '[pve-guest-plugins]';
    const LS_DISABLED = 'pve-guest-plugins.disabled';
    const LS_BREAK = 'pve-guest-plugins.break-hook';
    const TYPE_PREFIX = 'pgp-';
    const POLL_MS = 5000;
    const STALE_MS = 30000;
    const REQUEST_TIMEOUT_MS = 30000;
    const TAB_REFRESH_MS = 5000;
    const MIN_UI = [9, 2];
    const MAX_UI_MAJOR = 9;
    const FA_RE = /^(fa|x-fa)[a-z0-9 -]{0,80}$/;

    if (window.PVEGuestPlugins) {
        return; // loaded twice
    }
    const api = {
        version: '0.1.0',
        status: 'starting',
        reason: '',
    };
    window.PVEGuestPlugins = api;

    const script = document.currentScript;
    if (!script || !script.src) {
        api.status = 'off';
        api.reason = 'not loaded from a script tag';
        return;
    }
    const BASE = new URL(script.src).origin;

    function readLocal(key) {
        try {
            return window.localStorage.getItem(key);
        } catch (e) {
            return null;
        }
    }

    if (readLocal(LS_DISABLED)) {
        api.status = 'off';
        api.reason = `${LS_DISABLED} is set`;
        console.info(TAG, 'disabled by', LS_DISABLED);
        return;
    }

    // ------------------------------------------------------------------
    // Hook checks
    // ------------------------------------------------------------------

    const isFn = (v) => typeof v === 'function';
    const isObj = (v) => v !== null && typeof v === 'object';

    function uiVersionOK() {
        let m = /^(\d+)\.(\d+)/.exec(String(Proxmox.UIVersion || ''));
        if (!m) {
            return false;
        }
        let major = Number(m[1]),
            minor = Number(m[2]);
        if (major > MAX_UI_MAJOR) {
            return false;
        }
        return major > MIN_UI[0] || (major === MIN_UI[0] && minor >= MIN_UI[1]);
    }

    // Each check names one thing the loader relies on. All must pass.
    const CHECKS = {
        ext: () => isObj(Ext) && Ext.getVersion().getMajor() === 7,
        'ui-version': uiVersionOK,
        typeDefaults: () => isObj(PVE.tree.ResourceTree.typeDefaults),
        getTypeOrder: () => isFn(PVE.tree.ResourceTree.prototype.getTypeOrder),
        nodeSortFn: () => isFn(PVE.tree.ResourceTree.prototype.nodeSortFn),
        resourceStore: () => {
            let rs = PVE.data.ResourceStore;
            return (
                rs.isStore === true &&
                isFn(rs.setProxy) &&
                isFn(rs.getProxy().getUrl) &&
                /\/cluster\/resources$/.test(rs.getProxy().getUrl())
            );
        },
        setContent: () => isFn(PVE.StdWorkspace.prototype.setContent),
        panelConfig: () => !!Ext.ClassManager.get('PVE.panel.Config'),
        restProxy: () => !!Ext.ClassManager.get('Proxmox.RestProxy'),
        iconClass: () => isFn(PVE.Utils.get_object_icon_class),
        infoWidget: () => !!Ext.ClassManager.getByAlias('widget.pmxInfoWidget'),
        utils: () =>
            isFn(Proxmox.Utils.authOK) &&
            isFn(Proxmox.Utils.format_size) &&
            isFn(Proxmox.Utils.format_boolean) &&
            isFn(Proxmox.Utils.render_uptime) &&
            isFn(Proxmox.Utils.setErrorMask) &&
            isFn(Ext.util.Cookies.get) &&
            !!Proxmox.Setup.auth_cookie_name,
    };

    function failedChecks() {
        let broken = (readLocal(LS_BREAK) || '')
            .split(',')
            .map((s) => s.trim())
            .filter(Boolean);
        let failed = [];
        for (const [name, check] of Object.entries(CHECKS)) {
            let ok = false;
            try {
                ok = !!check();
            } catch (e) {
                ok = false;
            }
            if (!ok || broken.includes(name) || broken.includes('*')) {
                failed.push(name);
            }
        }
        return failed;
    }

    let failed;
    try {
        failed = failedChecks();
    } catch (e) {
        failed = ['exception: ' + e];
    }
    if (failed.length) {
        api.status = 'off';
        api.reason = 'missing or unexpected hooks: ' + failed.join(', ');
        console.warn(TAG, 'not enabled:', api.reason, '- the stock UI is untouched.');
        return;
    }

    // ------------------------------------------------------------------
    // Small helpers
    // ------------------------------------------------------------------

    const enc = (v) => Ext.htmlEncode(v === undefined || v === null ? '' : String(v));
    const fmt = (s, ...args) => s.replace(/\{(\d+)\}/g, (m, i) => (args[i] !== undefined ? String(args[i]) : m));

    const lang = String(Proxmox.defaultLang || 'en');
    const shortLang = lang.split(/[_-]/)[0];

    // tr picks the user's language from a manifest text (a string or a
    // {lang: text} map), falling back to English.
    function tr(text) {
        if (typeof text === 'string') {
            return text;
        }
        if (!isObj(text)) {
            return '';
        }
        for (const key of [lang, shortLang, 'en']) {
            if (typeof text[key] === 'string') {
                return text[key];
            }
        }
        for (const v of Object.values(text)) {
            if (typeof v === 'string') {
                return v;
            }
        }
        return '';
    }

    // Strings of the loader itself; common words go through PVE's gettext.
    const MSG = {
        en: {
            onNode: '{0} {1} on node {2}',
            lines: 'Lines',
            auto: 'Auto-refresh',
            noLines: 'No log lines.',
            noData: 'No data.',
            unsupported: 'Tab type "{0}" is not supported by this version of pve-guest-plugins.',
            failed: 'Request failed: {0}',
            denied: 'Permission denied.',
            gone: 'This object no longer exists.',
            lineCount: '{0} lines',
        },
        fr: {
            onNode: '{0} {1} sur le nœud {2}',
            lines: 'Lignes',
            auto: 'Actualisation auto',
            noLines: 'Aucune ligne de journal.',
            noData: 'Aucune donnée.',
            unsupported: "Le type d'onglet « {0} » n'est pas pris en charge par cette version de pve-guest-plugins.",
            failed: 'La requête a échoué : {0}',
            denied: 'Permission refusée.',
            gone: "Cet objet n'existe plus.",
            lineCount: '{0} lignes',
        },
    };
    const msg = (key) => (MSG[shortLang] || MSG.en)[key] || MSG.en[key] || key;

    // ------------------------------------------------------------------
    // Daemon API
    // ------------------------------------------------------------------

    class ApiError extends Error {
        constructor(status, message) {
            super(message);
            this.status = status;
        }
    }

    function authHeader() {
        if (!Proxmox.Utils.authOK()) {
            return null;
        }
        let ticket = Ext.util.Cookies.get(Proxmox.Setup.auth_cookie_name);
        if (!ticket) {
            return null;
        }
        return 'PVEAuthCookie=' + encodeURIComponent(ticket);
    }

    async function request(path, anonymous = false) {
        let headers = {};
        if (!anonymous) {
            let auth = authHeader();
            if (!auth) {
                throw new ApiError(401, 'not logged in');
            }
            headers.Authorization = auth;
        }
        let ctrl = new AbortController();
        let timer = setTimeout(() => ctrl.abort(), REQUEST_TIMEOUT_MS);
        let resp;
        try {
            resp = await fetch(BASE + path, {
                headers: headers,
                credentials: 'omit',
                cache: 'no-store',
                mode: 'cors',
                signal: ctrl.signal,
            });
        } catch (e) {
            throw new ApiError(0, e.name === 'AbortError' ? 'timeout' : String(e.message || e));
        } finally {
            clearTimeout(timer);
        }
        let body = null;
        try {
            body = await resp.json();
        } catch (e) {
            body = null;
        }
        if (!resp.ok) {
            let text = body && typeof body.error === 'string' ? body.error : resp.statusText;
            throw new ApiError(resp.status, text || 'HTTP ' + resp.status);
        }
        if (!isObj(body)) {
            throw new ApiError(resp.status, 'invalid JSON answer');
        }
        return body;
    }

    const encPath = (...parts) => parts.map((p) => encodeURIComponent(String(p))).join('/');
    const objectPath = (o, suffix = '') =>
        '/api/v1/nodes/' + encPath(o.node) + '/objects/' + encPath(o.plugin, o.endpoint, o.kind, o.objectId) + suffix;

    function errorText(err) {
        if (err instanceof ApiError) {
            if (err.status === 403) {
                return msg('denied');
            }
            if (err.status === 404) {
                return msg('gone');
            }
        }
        return fmt(msg('failed'), err && err.message ? err.message : String(err));
    }

    // ------------------------------------------------------------------
    // State
    // ------------------------------------------------------------------

    const state = {
        active: true,
        kinds: new Map(), // tree type -> { plugin, kind (manifest kind) }
        objects: [], // apiObjects from /api/v1/resources
        privs: {}, // node -> [privilege]
        user: null, // Proxmox.UserName the objects were fetched for
        lastOK: 0,
        lastErrors: '',
        restored: false,
    };

    const undo = [];

    function disable(reason) {
        if (!state.active) {
            return;
        }
        state.active = false;
        state.objects = [];
        api.status = 'off';
        api.reason = reason;
        console.warn(TAG, 'turned off:', reason);
        for (const fn of undo.reverse()) {
            try {
                fn();
            } catch (e) {
                console.warn(TAG, 'undo step failed', e);
            }
        }
        undo.length = 0;
    }
    api.disable = () => disable('disabled from the console');

    // wrap replaces obj[name] with a wrapper built from the original. The
    // wrapper must call the original when state.active is false, since it
    // stays in place if something else wrapped the method after us.
    function wrap(obj, name, build) {
        let orig = obj[name];
        let wrapped = build(orig);
        obj[name] = wrapped;
        undo.push(() => {
            if (obj[name] === wrapped) {
                obj[name] = orig;
            }
        });
    }

    const reported = new Set();
    function reportOnce(where, err) {
        let key = where + ': ' + err;
        if (!reported.has(key)) {
            reported.add(key);
            console.error(TAG, where, err);
        }
    }

    const typeName = (plugin, kind) => TYPE_PREFIX + plugin + '-' + kind;
    const isOurType = (type) => typeof type === 'string' && state.kinds.has(type);

    function statusLabel(kind, status) {
        let st = isObj(kind.statuses) ? kind.statuses[status] : undefined;
        return (st && tr(st.label)) || status || '';
    }

    // ------------------------------------------------------------------
    // Resource store
    // ------------------------------------------------------------------

    function toRecord(o) {
        let type = typeName(o.plugin, o.kind);
        let info = state.kinds.get(type);
        if (!info || typeof o.id !== 'string' || !o.id.startsWith('pgp/')) {
            return null;
        }
        let name = String(o.name || o.objectId);
        return {
            id: o.id,
            type: type,
            node: o.node,
            name: name,
            text: enc(name), // the tree renders text as HTML
            status: o.statusClass || 'unknown',
            qmpstatus: enc(statusLabel(info.kind, o.status)), // tree tooltip, HTML too
            uptime: Number(o.uptime) || 0,
            hastate: 'unmanaged',
            tags: '',
            pgp: o,
        };
    }

    // augment is the reader transform of the resource store: it appends our
    // objects to the /cluster/resources answer.
    function augment(data) {
        if (!state.active) {
            return data;
        }
        try {
            if (!isObj(data) || !Array.isArray(data.data)) {
                return data;
            }
            if (state.user !== Proxmox.UserName) {
                kick(); // first load after a login: fetch now
                return data;
            }
            if (state.objects.length === 0 || Date.now() - state.lastOK > STALE_MS) {
                return data;
            }
            // Only under nodes the user can see: the tree would otherwise
            // invent a node group for them.
            let nodes = new Set();
            for (const r of data.data) {
                if (r && r.type === 'node' && r.node) {
                    nodes.add(r.node);
                }
            }
            let extra = [];
            for (const o of state.objects) {
                let rec = o && nodes.has(o.node) ? toRecord(o) : null;
                if (rec) {
                    extra.push(rec);
                }
            }
            if (extra.length === 0) {
                return data;
            }
            return Object.assign({}, data, { data: data.data.concat(extra) });
        } catch (e) {
            reportOnce('augment', e);
            return data;
        }
    }

    function installStore() {
        let rstore = PVE.data.ResourceStore;
        let oldProxy = rstore.getProxy();
        // A proxy of our own. The PVEResources model proxy is shared with
        // other stores (the bulk start/stop VM selector, the HA editors),
        // which must never see plugin objects.
        let proxy = Ext.create('Proxmox.RestProxy', {
            url: oldProxy.getUrl(),
            model: rstore.getModel(),
            reader: {
                type: 'json',
                responseType: undefined,
                rootProperty: 'data',
                transform: augment,
            },
        });
        rstore.setProxy(proxy);
        undo.push(() => {
            if (rstore.getProxy() === proxy) {
                rstore.setProxy(oldProxy);
            }
        });

        // Reselect a plugin object remembered from the last visit: the tree
        // looked for it before our objects were there.
        let onLoad = function () {
            if (state.restored || !state.active || state.objects.length === 0) {
                return;
            }
            state.restored = true;
            setTimeout(() => {
                try {
                    let tree = Ext.ComponentQuery.query('pveResourceTree')[0];
                    let saved = Ext.state.Manager.getProvider().get('rid');
                    if (
                        tree &&
                        saved &&
                        typeof saved.value === 'string' &&
                        saved.value.startsWith('pgp/') &&
                        tree.getSelectionModel().getSelection().length === 0
                    ) {
                        tree.selectById(saved.value);
                    }
                } catch (e) {
                    reportOnce('restore selection', e);
                }
            }, 0);
        };
        rstore.on('load', onLoad);
        undo.push(() => rstore.un('load', onLoad));
    }

    // ------------------------------------------------------------------
    // Tree and workspace
    // ------------------------------------------------------------------

    function installTree() {
        let proto = PVE.tree.ResourceTree.prototype;

        wrap(
            proto,
            'getTypeOrder',
            (orig) =>
                function (type) {
                    if (state.active && isOurType(type)) {
                        let order = Number(state.kinds.get(type).kind.tree.order);
                        if (Number.isFinite(order)) {
                            return order;
                        }
                    }
                    return orig.apply(this, arguments);
                },
        );

        // Same type and not a guest: PVE sorts by id, which for us is often
        // a hash. Sort by name first.
        wrap(
            proto,
            'nodeSortFn',
            (orig) =>
                function (node1, node2) {
                    try {
                        let n1 = node1.data,
                            n2 = node2.data;
                        if (
                            state.active &&
                            n1.type === n2.type &&
                            isOurType(n1.type) &&
                            !n1.groupbyid &&
                            !n2.groupbyid
                        ) {
                            let res = String(n1.name).localeCompare(String(n2.name));
                            if (res !== 0) {
                                return res;
                            }
                        }
                    } catch (e) {
                        reportOnce('nodeSortFn', e);
                    }
                    return orig.apply(this, arguments);
                },
        );
    }

    function installWorkspace() {
        wrap(
            PVE.StdWorkspace.prototype,
            'setContent',
            (orig) =>
                function (comp) {
                    let ours = false;
                    try {
                        let data = comp && comp.pveSelNode && comp.pveSelNode.data;
                        ours = state.active && !!data && isOurType(data.type) && isObj(data.pgp);
                    } catch (e) {
                        ours = false;
                    }
                    if (!ours) {
                        return orig.apply(this, arguments);
                    }
                    try {
                        return orig.call(this, Object.assign({}, comp, { xtype: 'pgpPanelConfig', showSearch: false }));
                    } catch (e) {
                        reportOnce('setContent', e);
                        return orig.call(this, Object.assign({}, comp, { xtype: 'pvePanelConfig', showSearch: true }));
                    }
                },
        );
    }

    function installStyle() {
        let style = document.createElement('style');
        style.id = 'pve-guest-plugins-style';
        style.textContent = `
.pgp-log, .pgp-json {
    margin: 0;
    padding: 6px 10px;
    font-family: monospace;
    font-size: 12px;
    line-height: 1.4;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
}
.pgp-log .pgp-ts { opacity: 0.6; }
.pgp-log .pgp-src { opacity: 0.8; font-weight: bold; }
.pgp-log .pgp-stderr { color: #d9534f; }
.pgp-empty { padding: 10px; opacity: 0.7; }
`;
        document.head.appendChild(style);
        undo.push(() => style.remove());
        return style;
    }

    // ------------------------------------------------------------------
    // Types
    // ------------------------------------------------------------------

    function registerTypes(body, style) {
        let defaults = PVE.tree.ResourceTree.typeDefaults;
        let css = '';
        for (const plugin of Array.isArray(body.plugins) ? body.plugins : []) {
            for (const kind of Array.isArray(plugin.kinds) ? plugin.kinds : []) {
                if (!isObj(kind) || !isObj(kind.tree) || !kind.tree.show) {
                    continue;
                }
                let type = typeName(plugin.id, kind.kind);
                if (!/^pgp-[a-z][a-z0-9-]*$/.test(type) || defaults[type]) {
                    continue;
                }
                let iconCls = isObj(kind.icon) && FA_RE.test(kind.icon.fallback || '') ? kind.icon.fallback : 'fa fa-cube';
                if (typeof kind.iconUrl === 'string' && /^\/api\/v1\/icons\/[a-z0-9/_.-]+\.svg$/.test(kind.iconUrl)) {
                    let cls = 'pgp-icon-' + plugin.id + '-' + kind.kind;
                    let url = JSON.stringify(BASE + kind.iconUrl);
                    iconCls += ' ' + cls;
                    css += `
.${cls}::before {
    content: "" !important;
    display: inline-block;
    width: 1em;
    height: 1em;
    vertical-align: -0.125em;
    background-color: currentColor;
    -webkit-mask: url(${url}) center / contain no-repeat;
    mask: url(${url}) center / contain no-repeat;
}`;
                }
                defaults[type] = {
                    iconCls: iconCls,
                    text: enc(tr(isObj(kind.label) ? kind.label.plural : '') || type),
                };
                state.kinds.set(type, { plugin: plugin, kind: kind });
                undo.push(() => {
                    delete defaults[type];
                });
            }
        }
        style.textContent += css;
    }

    // ------------------------------------------------------------------
    // Polling
    // ------------------------------------------------------------------

    let pollTimer = null;
    let polling = false;

    async function poll() {
        clearTimeout(pollTimer);
        pollTimer = null;
        if (!state.active || polling) {
            return;
        }
        polling = true;
        try {
            if (!authHeader()) {
                state.objects = [];
                state.user = null;
            } else {
                let user = Proxmox.UserName;
                let body = await request('/api/v1/resources');
                state.objects = Array.isArray(body.data) ? body.data : [];
                state.privs = isObj(body.privs) ? body.privs : {};
                state.user = user;
                state.lastOK = Date.now();
                let errs = Array.isArray(body.errors) ? body.errors : [];
                let errText = errs.map((e) => `${e.plugin}/${e.endpoint}@${e.node}: ${e.message}`).join('; ');
                if (errText !== state.lastErrors) {
                    state.lastErrors = errText;
                    if (errText) {
                        console.warn(TAG, 'provider errors:', errText);
                    }
                }
            }
        } catch (e) {
            if (e instanceof ApiError && e.status === 401) {
                state.objects = [];
                state.user = null;
            } else {
                reportOnce('poll', e.message || e);
                if (Date.now() - state.lastOK > STALE_MS) {
                    state.objects = [];
                }
            }
        } finally {
            polling = false;
        }
        if (state.active) {
            pollTimer = setTimeout(poll, POLL_MS);
        }
    }

    // kick polls now, unless the types are not known yet, a poll runs or
    // the last kick was recent.
    let lastKick = 0;
    function kick() {
        if (state.kinds.size > 0 && !polling && pollTimer !== null && Date.now() - lastKick > POLL_MS && authHeader()) {
            lastKick = Date.now();
            setTimeout(poll, 0);
        }
    }

    // ------------------------------------------------------------------
    // Panels
    // ------------------------------------------------------------------

    const TAB_XTYPES = {
        summary: 'pgpSummaryTab',
        logs: 'pgpLogsTab',
        json: 'pgpJsonTab',
    };

    function nodeContext(comp) {
        let data = comp.pveSelNode.data;
        let info = state.kinds.get(data.type);
        return { data: data, o: data.pgp, kind: info.kind, plugin: info.plugin };
    }

    // every calls fn(true) once comp is rendered, then fn(false) every ms
    // while comp is shown, one call at a time, until comp is destroyed. It
    // returns a function that calls fn(true) now.
    function every(comp, ms, fn) {
        let timer = null;
        let busy = false;
        let tick = async function (force) {
            clearTimeout(timer);
            timer = null;
            if (comp.destroyed || comp.destroying) {
                return;
            }
            let shown = comp.rendered && comp.isVisible(true) && !document.hidden;
            if (!busy && (force || shown)) {
                busy = true;
                try {
                    await fn(!!force);
                } catch (e) {
                    reportOnce('refresh', e);
                } finally {
                    busy = false;
                }
            }
            if (!comp.destroyed && ms > 0) {
                timer = setTimeout(() => tick(false), ms);
            }
        };
        comp.on('destroy', () => clearTimeout(timer));
        comp.on('afterrender', () => tick(true), null, { single: true });
        return () => {
            if (!busy) {
                tick(true);
            }
        };
    }

    function setMask(comp, text) {
        Proxmox.Utils.setErrorMask(comp, text ? enc(text) : false);
    }

    function formatField(type, v) {
        if (v === undefined || v === null || v === '') {
            return '';
        }
        switch (type) {
            case 'date': {
                let n = Number(v);
                return Number.isFinite(n) && n > 0 ? Ext.Date.format(new Date(n * 1000), 'Y-m-d H:i:s') : String(v);
            }
            case 'bytes': {
                let n = Number(v);
                return Number.isFinite(n) ? Proxmox.Utils.format_size(n) : String(v);
            }
            case 'boolean':
                return Proxmox.Utils.format_boolean(!!v);
            case 'number':
                return String(v);
            default:
                return isObj(v) ? JSON.stringify(v) : String(v);
        }
    }

    // metricWidgets turns the manifest metrics into info widgets. A bytes
    // metric "x" with a "maxx" companion becomes one widget with a bar.
    function metricWidgets(kind) {
        let metrics = isObj(kind.metrics) ? kind.metrics : {};
        let items = [];
        for (const name of Object.keys(metrics).sort()) {
            let spec = metrics[name];
            if (name.startsWith('max') && metrics[name.slice(3)]) {
                continue;
            }
            let max = metrics['max' + name] && spec.unit === 'bytes' ? 'max' + name : null;
            items.push({
                xtype: 'pmxInfoWidget',
                title: enc(tr(spec.title) || name),
                printBar: spec.unit === 'fraction' || !!max,
                pgpMetric: { name: name, unit: spec.unit, max: max },
            });
        }
        return items;
    }

    function updateMetric(widget, metrics) {
        let m = widget.pgpMetric;
        let v = Number(metrics[m.name]);
        if (metrics[m.name] === undefined || !Number.isFinite(v)) {
            widget.updateValue('-', undefined);
            return;
        }
        switch (m.unit) {
            case 'fraction':
                widget.updateValue(enc((v * 100).toFixed(1) + ' %'), v);
                break;
            case 'bytes': {
                let max = m.max ? Number(metrics[m.max]) : NaN;
                if (max > 0) {
                    widget.updateValue(
                        enc(Proxmox.Utils.format_size(v) + ' / ' + Proxmox.Utils.format_size(max)),
                        v / max,
                    );
                } else {
                    widget.updateValue(enc(Proxmox.Utils.format_size(v)), undefined);
                }
                break;
            }
            default:
                widget.updateValue(enc(String(v)), undefined);
        }
    }

    // This file is strict mode code, where ExtJS callParent() cannot find
    // its caller: parent methods are called through their prototype.
    function definePanels() {
        Ext.define('PGP.panel.Config', {
            extend: 'PVE.panel.Config',
            alias: 'widget.pgpPanelConfig',

            showSearch: false,
            hstateid: 'pgptab',
            // The help button calls .replace() on this key on every tab
            // switch, so it must be a string. No PVE documentation covers
            // plugin objects: the key matches nothing and the button is
            // hidden below.
            onlineHelp: 'pve-guest-plugins',

            initComponent: function () {
                let me = this;
                let ctx = nodeContext(me);
                let have = new Set((isObj(state.privs) && state.privs[ctx.o.node]) || []);

                me.title = fmt(
                    msg('onNode'),
                    enc(tr(isObj(ctx.kind.label) ? ctx.kind.label.singular : '')),
                    ctx.data.text,
                    "'" + enc(ctx.o.node) + "'",
                );
                me.items = [];
                for (const tab of Array.isArray(ctx.kind.tabs) ? ctx.kind.tabs : []) {
                    if (!have.has(tab.privilege || 'VM.Audit')) {
                        continue;
                    }
                    me.items.push({
                        xtype: TAB_XTYPES[tab.kind] || 'pgpUnsupportedTab',
                        itemId: 'pgp-' + tab.id,
                        title: enc(tr(tab.title) || tab.id),
                        iconCls: FA_RE.test(tab.iconCls || '') ? tab.iconCls : 'fa fa-file-o',
                        pgpTab: tab,
                    });
                }
                if (me.items.length === 0) {
                    me.items.push({
                        xtype: 'component',
                        itemId: 'pgp-none',
                        title: enc(gettext('Summary')),
                        iconCls: 'fa fa-book',
                        cls: 'pgp-empty',
                        html: enc(msg('denied')),
                    });
                }
                PVE.panel.Config.prototype.initComponent.call(me);
                if (me.helpButton) {
                    me.helpButton.hide();
                }
            },
        });

        Ext.define('PGP.tab.Unsupported', {
            extend: 'Ext.Component',
            alias: 'widget.pgpUnsupportedTab',
            cls: 'pgp-empty',
            initComponent: function () {
                this.html = enc(fmt(msg('unsupported'), this.pgpTab ? this.pgpTab.kind : '?'));
                Ext.Component.prototype.initComponent.call(this);
            },
        });

        Ext.define('PGP.tab.Summary', {
            extend: 'Ext.panel.Panel',
            alias: 'widget.pgpSummaryTab',

            scrollable: true,
            bodyPadding: 10,
            layout: { type: 'vbox', align: 'stretch' },

            initComponent: function () {
                let me = this;
                let ctx = nodeContext(me);
                me.pgpCtx = ctx;
                let widgets = metricWidgets(ctx.kind);

                me.items = [
                    {
                        xtype: 'container',
                        itemId: 'metrics',
                        hidden: widgets.length === 0,
                        layout: { type: 'hbox', align: 'stretch' },
                        margin: '0 0 10 0',
                        defaults: { flex: 1, margin: '0 20 0 0' },
                        items: widgets,
                    },
                    {
                        xtype: 'grid',
                        itemId: 'props',
                        hideHeaders: true,
                        disableSelection: true,
                        border: true,
                        store: { fields: ['k', 'v'], data: [] },
                        columns: [
                            { dataIndex: 'k', width: 220, renderer: (v) => enc(v) },
                            { dataIndex: 'v', flex: 1, cellWrap: true, renderer: (v) => enc(v) },
                        ],
                    },
                ];
                Ext.panel.Panel.prototype.initComponent.call(me);
                me.fill(ctx.o, null);
                every(me, TAB_REFRESH_MS, () => me.reload());
            },

            fill: function (o, metrics) {
                let me = this;
                let kind = me.pgpCtx.kind;
                let rows = [{ k: gettext('Status'), v: statusLabel(kind, o.status) }];
                if (Number(o.uptime) > 0) {
                    rows.push({ k: gettext('Uptime'), v: Proxmox.Utils.render_uptime(Number(o.uptime)) });
                }
                rows.push({ k: gettext('Node'), v: o.node });
                let fields = isObj(o.fields) ? o.fields : {};
                for (const f of Array.isArray(kind.fields) ? kind.fields : []) {
                    let v = formatField(f.type, fields[f.name]);
                    if (v !== '') {
                        rows.push({ k: tr(f.title) || f.name, v: v });
                    }
                }
                me.down('#props').getStore().setData(rows);
                if (metrics) {
                    for (const w of me.down('#metrics').query('pmxInfoWidget')) {
                        updateMetric(w, metrics);
                    }
                }
            },

            reload: async function () {
                let me = this;
                try {
                    let body = await request(objectPath(me.pgpCtx.o));
                    if (me.destroyed) {
                        return;
                    }
                    setMask(me, null);
                    me.fill(isObj(body.object) ? body.object : me.pgpCtx.o, isObj(body.metrics) ? body.metrics : {});
                } catch (e) {
                    if (!me.destroyed) {
                        setMask(me, errorText(e));
                    }
                }
            },
        });

        Ext.define('PGP.tab.Logs', {
            extend: 'Ext.panel.Panel',
            alias: 'widget.pgpLogsTab',

            layout: 'fit',

            initComponent: function () {
                let me = this;
                me.pgpCtx = nodeContext(me);
                me.pgpFirst = true;
                let refresh = null;
                me.tbar = [
                    {
                        xtype: 'combobox',
                        itemId: 'tail',
                        fieldLabel: enc(msg('lines')),
                        labelWidth: 50,
                        width: 140,
                        editable: false,
                        store: [100, 500, 2000, 5000],
                        value: 500,
                        listeners: { change: () => refresh && refresh() },
                    },
                    {
                        xtype: 'button',
                        text: gettext('Reload'),
                        iconCls: 'fa fa-refresh',
                        handler: () => refresh && refresh(),
                    },
                    {
                        xtype: 'checkbox',
                        itemId: 'auto',
                        boxLabel: enc(msg('auto')),
                        value: true,
                    },
                    '->',
                    { xtype: 'tbtext', itemId: 'count' },
                ];
                me.items = [{ xtype: 'component', itemId: 'out', scrollable: true, cls: 'pgp-log' }];
                Ext.panel.Panel.prototype.initComponent.call(me);
                refresh = every(me, TAB_REFRESH_MS, (force) => me.reload(force));
            },

            reload: async function (force) {
                let me = this;
                if (!force && !me.down('#auto').getValue()) {
                    return;
                }
                let tail = Number(me.down('#tail').getValue()) || 500;
                try {
                    let body = await request(objectPath(me.pgpCtx.o, '/logs?tail=' + tail));
                    if (me.destroyed) {
                        return;
                    }
                    setMask(me, null);
                    me.showLines(Array.isArray(body.lines) ? body.lines : []);
                } catch (e) {
                    if (!me.destroyed) {
                        setMask(me, errorText(e));
                    }
                }
            },

            showLines: function (lines) {
                let me = this;
                let out = me.down('#out');
                let dom = out.getEl() && out.getEl().dom;
                let atBottom = !dom || me.pgpFirst || dom.scrollTop + dom.clientHeight >= dom.scrollHeight - 30;
                let html = [];
                for (const l of lines) {
                    if (!isObj(l)) {
                        continue;
                    }
                    let cls = l.s === 'stderr' ? ' class="pgp-stderr"' : '';
                    let ts = l.t
                        ? `<span class="pgp-ts">${enc(Ext.Date.format(new Date(Number(l.t)), 'Y-m-d H:i:s'))}</span> `
                        : '';
                    let src =
                        l.s && l.s !== 'stdout' && l.s !== 'stderr' ? `<span class="pgp-src">${enc(l.s)}</span> ` : '';
                    html.push(`<div${cls}>${ts}${src}${enc(l.m)}</div>`);
                }
                out.update(html.length ? html.join('') : `<div class="pgp-empty">${enc(msg('noLines'))}</div>`);
                me.down('#count').setText(enc(fmt(msg('lineCount'), html.length)));
                if (atBottom && dom) {
                    dom.scrollTop = dom.scrollHeight;
                }
                me.pgpFirst = false;
            },
        });

        Ext.define('PGP.tab.Json', {
            extend: 'Ext.panel.Panel',
            alias: 'widget.pgpJsonTab',

            layout: 'fit',

            initComponent: function () {
                let me = this;
                me.pgpCtx = nodeContext(me);
                let refresh = null;
                me.tbar = [
                    {
                        xtype: 'button',
                        text: gettext('Reload'),
                        iconCls: 'fa fa-refresh',
                        handler: () => refresh && refresh(),
                    },
                ];
                me.items = [{ xtype: 'component', itemId: 'out', scrollable: true, cls: 'pgp-json' }];
                Ext.panel.Panel.prototype.initComponent.call(me);
                refresh = every(me, 0, () => me.reload());
            },

            reload: async function () {
                let me = this;
                try {
                    let body = await request(objectPath(me.pgpCtx.o));
                    if (me.destroyed) {
                        return;
                    }
                    setMask(me, null);
                    let text = body.raw === undefined ? msg('noData') : JSON.stringify(body.raw, null, 2);
                    me.down('#out').update(enc(text));
                } catch (e) {
                    if (!me.destroyed) {
                        setMask(me, errorText(e));
                    }
                }
            },
        });
    }

    // ------------------------------------------------------------------
    // Start
    // ------------------------------------------------------------------

    let style;
    try {
        definePanels();
        style = installStyle();
        installTree();
        installWorkspace();
        installStore();
    } catch (e) {
        disable('install failed: ' + e);
        return;
    }
    api.status = 'loading types';

    (async function start() {
        let body = null;
        for (let attempt = 0; state.active && !body; attempt++) {
            try {
                body = await request('/api/v1/types', true);
            } catch (e) {
                reportOnce('types', e.message || e);
                await new Promise((r) => setTimeout(r, Math.min(30000, 1000 * 2 ** Math.min(attempt, 5))));
            }
        }
        if (!state.active) {
            return;
        }
        try {
            registerTypes(body, style);
        } catch (e) {
            disable('type registration failed: ' + e);
            return;
        }
        api.status = 'active';
        api.reason = '';
        console.info(TAG, 'active:', state.kinds.size, 'object types from', BASE);
        poll();
    })();
})();
