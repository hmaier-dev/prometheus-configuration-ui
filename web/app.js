// Prometheus Config UI – frontend logic (Alpine.js)

async function api(method, url, body, rawText) {
  const opts = { method, headers: { 'X-PromGUI': '1' } };
  if (body !== undefined) {
    opts.headers['Content-Type'] = rawText ? 'text/plain' : 'application/json';
    opts.body = rawText ? body : JSON.stringify(body);
  }
  const r = await fetch(url, opts);
  if (r.status === 401) { location.href = '/auth/login'; throw new Error('nicht angemeldet'); }
  const t = await r.text();
  let d; try { d = JSON.parse(t); } catch { d = t; }
  if (!r.ok) { const e = new Error((d && d.error) || t || r.statusText); e.data = d; throw e; }
  return d;
}

const clone = (o) => (o === undefined ? undefined : JSON.parse(JSON.stringify(o)));
const kvFromObj = (o) => Object.entries(o || {}).map(([k, v]) => ({ k, v: String(v) }));
const objFromKv = (arr) => { const o = {}; for (const { k, v } of arr || []) if (k && k.trim()) o[k.trim()] = v; return o; };
const splitLines = (t) => (t || '').split(/[\n,]/).map((s) => s.trim()).filter(Boolean);
const isEmpty = (v) => v === '' || v === null || v === undefined || (Array.isArray(v) && !v.length) ||
  (typeof v === 'object' && !Array.isArray(v) && !Object.keys(v).length);
const prune = (o) => { for (const k of Object.keys(o)) if (isEmpty(o[k])) delete o[k]; return o; };
const pick = (o, keys) => { const r = {}; for (const k of Object.keys(o || {})) if (!keys.includes(k)) r[k] = o[k]; return r; };
const dumpYaml = (o) => (isEmpty(o) ? '' : jsyaml.dump(o, { lineWidth: -1, noRefs: true }));
function loadYaml(text, what) {
  if (!text || !text.trim()) return {};
  let v;
  try { v = jsyaml.load(text); } catch (e) { throw new Error(`YAML-Fehler in "${what}": ${e.message}`); }
  if (v === null || v === undefined) return {};
  if (typeof v !== 'object' || Array.isArray(v)) throw new Error(`"${what}" muss ein YAML-Mapping (key: value) sein`);
  return v;
}

// ---------- Scrape jobs ----------
const JOB_KEYS = ['job_name', 'scrape_interval', 'scrape_timeout', 'metrics_path', 'scheme', 'honor_labels',
  'honor_timestamps', 'sample_limit', 'params', 'static_configs', 'file_sd_configs', 'basic_auth',
  'authorization', 'tls_config', 'relabel_configs', 'metric_relabel_configs'];
const TLS_KEYS = ['insecure_skip_verify', 'ca_file', 'cert_file', 'key_file', 'server_name'];
const RELABEL_ACTIONS = ['replace', 'keep', 'drop', 'keepequal', 'dropequal', 'hashmod', 'labelmap', 'labeldrop', 'labelkeep', 'lowercase', 'uppercase'];
const SD_TYPES = ['kubernetes_sd_configs', 'consul_sd_configs', 'dns_sd_configs', 'http_sd_configs', 'ec2_sd_configs',
  'azure_sd_configs', 'gce_sd_configs', 'openstack_sd_configs', 'docker_sd_configs', 'dockerswarm_sd_configs',
  'nomad_sd_configs', 'eureka_sd_configs', 'hetzner_sd_configs', 'kuma_sd_configs', 'linode_sd_configs',
  'marathon_sd_configs', 'nerve_sd_configs', 'puppetdb_sd_configs', 'scaleway_sd_configs', 'serverset_sd_configs',
  'triton_sd_configs', 'uyuni_sd_configs', 'vultr_sd_configs', 'ionos_sd_configs', 'lightsail_sd_configs', 'digitalocean_sd_configs'];

const SNIPPETS = {
  'Kubernetes Pods': { kubernetes_sd_configs: [{ role: 'pod' }] },
  'Consul': { consul_sd_configs: [{ server: 'consul.service:8500', services: [] }] },
  'DNS SRV': { dns_sd_configs: [{ names: ['_prometheus._tcp.example.com'], type: 'SRV' }] },
  'HTTP SD': { http_sd_configs: [{ url: 'http://example.com/targets', refresh_interval: '60s' }] },
  'Blackbox (Probe)': { params: { module: ['http_2xx'] }, metrics_path: '/probe' },
  'Weitere Limits': { label_limit: 0, target_limit: 0, body_size_limit: '0', enable_http2: true, follow_redirects: true },
};

function relabelToForm(r) {
  return {
    source_labels: (r.source_labels || []).join(', '), separator: r.separator ?? '', regex: r.regex ?? '',
    target_label: r.target_label ?? '', replacement: r.replacement ?? '', action: r.action || 'replace',
    modulus: r.modulus ?? '', _rest: pick(r, ['source_labels', 'separator', 'regex', 'target_label', 'replacement', 'action', 'modulus']),
  };
}
function formToRelabel(f) {
  const r = { ...f._rest };
  const sl = splitLines(f.source_labels);
  if (sl.length) r.source_labels = sl;
  for (const k of ['separator', 'regex', 'target_label', 'replacement']) if (f[k] !== '') r[k] = f[k];
  if (f.action && f.action !== 'replace') r.action = f.action;
  if (f.modulus !== '' && f.modulus !== null) r.modulus = Number(f.modulus);
  return r;
}

function jobToForm(job) {
  const j = clone(job || {});
  let auth = { type: 'none', username: '', password: '', password_file: '', authType: 'Bearer', credentials: '', credentials_file: '' };
  if (j.basic_auth) Object.assign(auth, { type: 'basic' }, j.basic_auth);
  else if (j.authorization) Object.assign(auth, { type: 'bearer', authType: j.authorization.type || 'Bearer' }, j.authorization);
  const tls = j.tls_config || {};
  return {
    _orig: j,
    job_name: j.job_name || '', scrape_interval: j.scrape_interval || '', scrape_timeout: j.scrape_timeout || '',
    metrics_path: j.metrics_path || '', scheme: j.scheme || '',
    honor_labels: !!j.honor_labels, honor_timestamps: j.honor_timestamps !== false,
    sample_limit: j.sample_limit ?? '',
    params: Object.entries(j.params || {}).map(([k, v]) => ({ k, v: (Array.isArray(v) ? v : [v]).join(', ') })),
    static: (j.static_configs || []).map((s) => ({ targets: (s.targets || []).join('\n'), labels: kvFromObj(s.labels) })),
    fileSD: (j.file_sd_configs || []).map((s) => ({ files: (s.files || []).join('\n'), refresh_interval: s.refresh_interval || '' })),
    auth,
    tls: Object.fromEntries(TLS_KEYS.map((k) => [k, tls[k] ?? (k === 'insecure_skip_verify' ? false : '')])),
    relabel: (j.relabel_configs || []).map(relabelToForm),
    metricRelabel: (j.metric_relabel_configs || []).map(relabelToForm),
    extraYaml: dumpYaml(pick(j, JOB_KEYS)),
  };
}

function formToJob(f) {
  if (!f.job_name.trim()) throw new Error('job_name ist ein Pflichtfeld');
  const o = f._orig || {};
  const j = {
    job_name: f.job_name.trim(), scrape_interval: f.scrape_interval, scrape_timeout: f.scrape_timeout,
    metrics_path: f.metrics_path, scheme: f.scheme,
  };
  if (f.honor_labels) j.honor_labels = true;
  if (!f.honor_timestamps) j.honor_timestamps = false;
  if (f.sample_limit !== '' && f.sample_limit !== null) j.sample_limit = Number(f.sample_limit);
  j.params = {};
  for (const { k, v } of f.params) if (k.trim()) j.params[k.trim()] = splitLines(v);
  j.static_configs = f.static.map((s) => prune({ targets: splitLines(s.targets), labels: objFromKv(s.labels) })).filter((s) => !isEmpty(s));
  j.file_sd_configs = f.fileSD.map((s) => prune({ files: splitLines(s.files), refresh_interval: s.refresh_interval })).filter((s) => !isEmpty(s));
  const a = f.auth;
  if (a.type === 'basic') {
    j.basic_auth = prune({ ...pick(o.basic_auth, ['username', 'password', 'password_file']), username: a.username, password: a.password, password_file: a.password_file });
  } else if (a.type === 'bearer') {
    j.authorization = prune({ ...pick(o.authorization, ['type', 'credentials', 'credentials_file']),
      type: a.authType && a.authType !== 'Bearer' ? a.authType : '', credentials: a.credentials, credentials_file: a.credentials_file });
  }
  const tls = { ...pick(o.tls_config, TLS_KEYS) };
  for (const k of TLS_KEYS) if (f.tls[k] !== '' && f.tls[k] !== false) tls[k] = f.tls[k];
  j.tls_config = tls;
  j.relabel_configs = f.relabel.map(formToRelabel);
  j.metric_relabel_configs = f.metricRelabel.map(formToRelabel);
  prune(j);
  const extra = loadYaml(f.extraYaml, 'Weitere Parameter');
  for (const k of Object.keys(extra)) if (JOB_KEYS.includes(k)) throw new Error(`"${k}" bitte im Formular bearbeiten, nicht im YAML-Feld`);
  return { ...j, ...extra };
}

function jobSummary(job) {
  const st = (job.static_configs || []).reduce((n, s) => n + (s.targets || []).length, 0);
  const sd = Object.keys(job).filter((k) => k.endsWith('_sd_configs')).map((k) => k.replace('_sd_configs', ''));
  return { staticCount: st, sd };
}

// ---------- Rules ----------
const RULE_KEYS = ['alert', 'record', 'expr', 'for', 'keep_firing_for', 'labels', 'annotations'];
function ruleToForm(r) {
  r = clone(r || {});
  const ann = kvFromObj(r.annotations);
  for (const k of ['summary', 'description']) if (r.record === undefined && !ann.find((a) => a.k === k)) ann.push({ k, v: '' });
  return {
    _orig: r, kind: r.record !== undefined ? 'record' : 'alert', name: r.alert ?? r.record ?? '', expr: r.expr ?? '',
    for: r.for ?? '', keep_firing_for: r.keep_firing_for ?? '', labels: kvFromObj(r.labels), annotations: ann,
    extraYaml: dumpYaml(pick(r, RULE_KEYS)),
  };
}
function formToRule(f) {
  if (!f.name.trim()) throw new Error('Name ist ein Pflichtfeld');
  if (!String(f.expr).trim()) throw new Error('PromQL-Ausdruck (expr) ist ein Pflichtfeld');
  const r = {};
  r[f.kind] = f.name.trim();
  r.expr = f.expr;
  if (f.kind === 'alert') {
    if (f.for) r.for = f.for;
    if (f.keep_firing_for) r.keep_firing_for = f.keep_firing_for;
  }
  r.labels = objFromKv(f.labels);
  if (f.kind === 'alert') r.annotations = objFromKv(f.annotations.filter((a) => a.v !== ''));
  prune(r);
  return { ...r, ...loadYaml(f.extraYaml, 'Weitere Parameter') };
}

// ---------- App ----------
function app() {
  return {
    view: 'jobs',
    st: null,
    loading: true,
    busy: false,
    toasts: [],
    cfg: null, cfgMeta: {},
    rules: {}, sd: {},
    search: '',
    // editors
    jobEdit: null, jobTab: 'general',
    ruleEdit: null, groupEdit: null,
    sdEdit: null,
    globalForm: null, sections: [],
    rawFile: '', rawText: '', rawMeta: null, rawOpen: '',
    draft: [], validation: null, commitMsg: '', commitResult: null,
    history: [], historyFile: '',
    settingsForm: null, settingsTest: null,
    changeLog: JSON.parse(localStorage.getItem('promgui.changelog') || '[]'),
    RELABEL_ACTIONS, SNIPPETS, SD_TYPES,

    async init() {
      await this.refresh();
      const h = location.hash.slice(1);
      this.go(h || (this.st?.repo?.ready ? 'jobs' : 'settings'));
      window.addEventListener('hashchange', () => this.go(location.hash.slice(1) || 'jobs'));
    },

    toast(msg, type = 'ok') {
      const id = Math.random();
      this.toasts.push({ id, msg, type });
      setTimeout(() => (this.toasts = this.toasts.filter((t) => t.id !== id)), type === 'err' ? 9000 : 3500);
    },
    async run(fn, okMsg) {
      this.busy = true;
      try { const r = await fn(); if (okMsg) this.toast(okMsg); return r; }
      catch (e) { this.toast(e.message, 'err'); console.error(e); }
      finally { this.busy = false; }
    },
    log(entry) {
      this.changeLog.push(entry);
      localStorage.setItem('promgui.changelog', JSON.stringify(this.changeLog));
    },
    clearLog() { this.changeLog = []; localStorage.removeItem('promgui.changelog'); },

    go(v) {
      this.view = v;
      if (location.hash.slice(1) !== v) history.replaceState(null, '', '#' + v);
      if (v === 'changes') this.loadDraft();
      if (v === 'history') this.loadHistory();
      if (v === 'settings') this.settingsForm = { ...this.st.settings, token: '' };
      if (v === 'global') this.initGlobal();
    },

    get cfgPath() { return this.st?.settings?.configPath; },
    get jobs() { return this.cfg?.scrape_configs || []; },
    get filteredJobs() {
      const q = this.search.toLowerCase();
      return this.jobs.map((j, i) => ({ j, i })).filter(({ j }) => !q || JSON.stringify(j).toLowerCase().includes(q));
    },
    get draftCount() { return this.st?.drafts?.length || 0; },
    isDraft(p) { return (this.st?.drafts || []).includes(p); },

    async refresh() {
      this.loading = true;
      try {
        this.st = await api('GET', '/api/state');
        if (this.st.repo.ready) await this.loadDocs();
      } catch (e) { this.toast(e.message, 'err'); }
      this.loading = false;
    },
    async loadDocs() {
      const c = await api('GET', '/api/doc?file=' + encodeURIComponent(this.cfgPath));
      this.cfg = c.data || {};
      this.cfgMeta = c;
      const rules = {}, sd = {};
      await Promise.all([
        ...this.st.ruleFiles.filter((f) => f.exists).map(async (f) => {
          rules[f.path] = (await api('GET', '/api/doc?file=' + encodeURIComponent(f.path))).data || {};
        }),
        ...this.st.sdFiles.filter((f) => f.exists).map(async (f) => {
          sd[f.path] = (await api('GET', '/api/doc?file=' + encodeURIComponent(f.path))).data || [];
        }),
      ]);
      this.rules = rules; this.sd = sd;
    },
    async reloadState() { this.st = await api('GET', '/api/state'); },
    async sync() {
      await this.run(async () => { await api('POST', '/api/sync'); await this.refresh(); }, 'Mit Git synchronisiert');
    },

    async putDoc(file, key, value) {
      const r = await api('PUT', `/api/doc?file=${encodeURIComponent(file)}&key=${encodeURIComponent(key)}`, value);
      await this.reloadState();
      return r.data;
    },

    // ----- jobs -----
    newJob() { this.jobEdit = { index: -1, f: jobToForm({ job_name: '', static_configs: [{ targets: [] }] }) }; this.jobTab = 'general'; },
    editJob(i) { this.jobEdit = { index: i, f: jobToForm(this.jobs[i]) }; this.jobTab = 'general'; },
    dupJob(i) {
      const j = clone(this.jobs[i]); j.job_name += '-kopie';
      this.jobEdit = { index: -1, f: jobToForm(j) }; this.jobTab = 'general';
    },
    async saveJob() {
      await this.run(async () => {
        const job = formToJob(this.jobEdit.f);
        const list = clone(this.jobs);
        if (list.some((j, i) => j.job_name === job.job_name && i !== this.jobEdit.index)) throw new Error(`Job "${job.job_name}" existiert bereits`);
        if (this.jobEdit.index < 0) list.push(job); else list[this.jobEdit.index] = job;
        this.cfg = await this.putDoc(this.cfgPath, 'scrape_configs', list);
        this.log(`${this.jobEdit.index < 0 ? 'Job hinzugefügt' : 'Job geändert'}: ${job.job_name}`);
        this.jobEdit = null;
        await this.loadDocs();
      }, 'Job gespeichert (noch nicht committet)');
    },
    async deleteJob(i) {
      const name = this.jobs[i].job_name;
      if (!confirm(`Job "${name}" wirklich löschen?`)) return;
      await this.run(async () => {
        const list = clone(this.jobs); list.splice(i, 1);
        this.cfg = await this.putDoc(this.cfgPath, 'scrape_configs', list);
        this.log(`Job gelöscht: ${name}`);
      }, 'Job gelöscht (noch nicht committet)');
    },
    applySnippet(name) {
      const cur = loadYaml(this.jobEdit.f.extraYaml, 'Weitere Parameter');
      this.jobEdit.f.extraYaml = dumpYaml({ ...cur, ...clone(SNIPPETS[name]) });
    },
    jobSummary,

    // ----- rules -----
    get ruleFiles() { return this.st?.ruleFiles || []; },
    groupsOf(file) { return this.rules[file]?.groups || []; },
    filteredRules(group) {
      const q = this.search.toLowerCase();
      return (group.rules || []).map((r, i) => ({ r, i })).filter(({ r }) => !q || JSON.stringify(r).toLowerCase().includes(q));
    },
    ruleCount(kind) {
      let n = 0;
      for (const f of Object.values(this.rules)) for (const g of f.groups || []) for (const r of g.rules || []) if (r[kind] !== undefined) n++;
      return n;
    },
    async saveGroups(file, groups, msg) {
      const data = await this.putDoc(file, 'groups', groups);
      this.rules[file] = data;
      if (msg) this.log(msg);
    },
    newRule(file, gi) { this.ruleEdit = { file, gi, ri: -1, f: ruleToForm({ alert: '', expr: '', for: '5m', labels: { severity: 'warning' } }) }; },
    editRule(file, gi, ri) { this.ruleEdit = { file, gi, ri, f: ruleToForm(this.groupsOf(file)[gi].rules[ri]) }; },
    dupRule(file, gi, ri) {
      const r = clone(this.groupsOf(file)[gi].rules[ri]);
      if (r.alert) r.alert += 'Copy'; else r.record += ':copy';
      this.ruleEdit = { file, gi, ri: -1, f: ruleToForm(r) };
    },
    async saveRule() {
      await this.run(async () => {
        const e = this.ruleEdit;
        const rule = formToRule(e.f);
        const groups = clone(this.groupsOf(e.file));
        const g = groups[e.gi]; g.rules = g.rules || [];
        if (e.ri < 0) g.rules.push(rule); else g.rules[e.ri] = rule;
        await this.saveGroups(e.file, groups, `${e.f.kind === 'alert' ? 'Alert' : 'Recording Rule'} ${e.ri < 0 ? 'hinzugefügt' : 'geändert'}: ${e.f.name}`);
        this.ruleEdit = null;
      }, 'Regel gespeichert (noch nicht committet)');
    },
    async deleteRule(file, gi, ri) {
      const r = this.groupsOf(file)[gi].rules[ri];
      const name = r.alert || r.record;
      if (!confirm(`Regel "${name}" wirklich löschen?`)) return;
      await this.run(async () => {
        const groups = clone(this.groupsOf(file)); groups[gi].rules.splice(ri, 1);
        await this.saveGroups(file, groups, `Regel gelöscht: ${name}`);
      }, 'Regel gelöscht (noch nicht committet)');
    },
    newGroup(file) { this.groupEdit = { file, gi: -1, name: '', interval: '', limit: '' }; },
    editGroup(file, gi) {
      const g = this.groupsOf(file)[gi];
      this.groupEdit = { file, gi, name: g.name, interval: g.interval || '', limit: g.limit ?? '' };
    },
    async saveGroup() {
      await this.run(async () => {
        const e = this.groupEdit;
        if (!e.name.trim()) throw new Error('Gruppenname fehlt');
        const groups = clone(this.groupsOf(e.file));
        if (groups.some((g, i) => g.name === e.name.trim() && i !== e.gi)) throw new Error('Gruppenname existiert bereits in dieser Datei');
        const g = e.gi < 0 ? { name: '', rules: [] } : groups[e.gi];
        g.name = e.name.trim();
        if (e.interval) g.interval = e.interval; else delete g.interval;
        if (e.limit !== '' && e.limit !== null) g.limit = Number(e.limit); else delete g.limit;
        if (e.gi < 0) groups.push(g);
        await this.saveGroups(e.file, groups, `Regelgruppe ${e.gi < 0 ? 'angelegt' : 'geändert'}: ${g.name}`);
        this.groupEdit = null;
      }, 'Gruppe gespeichert');
    },
    async deleteGroup(file, gi) {
      const g = this.groupsOf(file)[gi];
      if (!confirm(`Gruppe "${g.name}" mit ${(g.rules || []).length} Regeln löschen?`)) return;
      await this.run(async () => {
        const groups = clone(this.groupsOf(file)); groups.splice(gi, 1);
        await this.saveGroups(file, groups, `Regelgruppe gelöscht: ${g.name}`);
      }, 'Gruppe gelöscht');
    },
    async newRuleFile() {
      const name = prompt('Name der neuen Regeldatei (relativ zur prometheus.yml):', 'rules/neue-alerts.yml');
      if (!name) return;
      await this.run(async () => {
        await api('POST', '/api/rulefile', { name });
        this.log(`Regeldatei angelegt: ${name}`);
        await this.refresh();
      }, 'Regeldatei angelegt und in rule_files eingetragen');
    },
    severityClass(s) {
      return { critical: 'bg-red-100 text-red-800', warning: 'bg-amber-100 text-amber-800', info: 'bg-sky-100 text-sky-800' }[s] || 'bg-slate-100 text-slate-700';
    },
    setSeverity(sev) {
      const l = this.ruleEdit.f.labels; const x = l.find((a) => a.k === 'severity');
      if (x) x.v = sev; else l.unshift({ k: 'severity', v: sev });
    },

    // ----- file_sd targets -----
    sdGroups(file) { return Array.isArray(this.sd[file]) ? this.sd[file] : []; },
    editSD(file) {
      this.sdEdit = { file, groups: this.sdGroups(file).map((g) => ({ targets: (g.targets || []).join('\n'), labels: kvFromObj(g.labels) })) };
      if (!this.sdEdit.groups.length) this.sdEdit.groups.push({ targets: '', labels: [] });
    },
    async saveSD() {
      await this.run(async () => {
        const e = this.sdEdit;
        const groups = e.groups.map((g) => prune({ targets: splitLines(g.targets), labels: objFromKv(g.labels) })).filter((g) => g.targets);
        this.sd[e.file] = await this.putDoc(e.file, '', groups);
        this.log(`Targets geändert: ${e.file}`);
        this.sdEdit = null;
        await this.loadDocs();
      }, 'Targets gespeichert (noch nicht committet)');
    },
    jobsUsing(file) {
      return this.jobs.filter((j) => (j.file_sd_configs || []).some((s) => (s.files || []).length)).filter((j) =>
        this.st.sdFiles.some((f) => f.path === file && (j.file_sd_configs || []).some((s) => (s.files || []).includes(f.pattern)))).map((j) => j.job_name);
    },

    // ----- global & other sections -----
    initGlobal() {
      const g = this.cfg?.global || {};
      this.globalForm = {
        scrape_interval: g.scrape_interval || '', scrape_timeout: g.scrape_timeout || '', evaluation_interval: g.evaluation_interval || '',
        external_labels: kvFromObj(g.external_labels), extraYaml: dumpYaml(pick(g, ['scrape_interval', 'scrape_timeout', 'evaluation_interval', 'external_labels'])),
        rule_files: (this.cfg?.rule_files || []).join('\n'),
      };
      this.sections = Object.keys(this.cfg || {}).filter((k) => !['global', 'scrape_configs', 'rule_files'].includes(k))
        .map((k) => ({ key: k, yaml: jsyaml.dump(this.cfg[k], { lineWidth: -1 }) }));
    },
    async saveGlobal() {
      await this.run(async () => {
        const f = this.globalForm;
        const g = prune({ scrape_interval: f.scrape_interval, scrape_timeout: f.scrape_timeout, evaluation_interval: f.evaluation_interval, external_labels: objFromKv(f.external_labels) });
        Object.assign(g, loadYaml(f.extraYaml, 'Weitere globale Parameter'));
        await this.putDoc(this.cfgPath, 'global', g);
        this.cfg = await this.putDoc(this.cfgPath, 'rule_files', splitLines(f.rule_files).length ? splitLines(f.rule_files) : null);
        this.log('Globale Einstellungen geändert');
        await this.loadDocs(); this.initGlobal();
      }, 'Gespeichert (noch nicht committet)');
    },
    addSection(key) {
      if (!key || this.sections.some((s) => s.key === key)) return;
      const tpl = {
        alerting: { alertmanagers: [{ static_configs: [{ targets: ['alertmanager:9093'] }] }] },
        remote_write: [{ url: 'https://remote.example.com/api/v1/write' }],
        remote_read: [{ url: 'https://remote.example.com/api/v1/read' }],
        storage: { tsdb: { out_of_order_time_window: '0s' } },
      }[key] || {};
      this.sections.push({ key, yaml: jsyaml.dump(tpl, { lineWidth: -1 }) });
    },
    async saveSection(s) {
      await this.run(async () => {
        let v; try { v = jsyaml.load(s.yaml); } catch (e) { throw new Error(`YAML-Fehler in ${s.key}: ${e.message}`); }
        this.cfg = await this.putDoc(this.cfgPath, s.key, v ?? null);
        this.log(`Bereich ${s.key} geändert`);
        this.initGlobal();
      }, `${s.key} gespeichert (noch nicht committet)`);
    },
    async removeSection(s) {
      if (!confirm(`Bereich "${s.key}" komplett entfernen?`)) return;
      await this.run(async () => {
        this.cfg = await this.putDoc(this.cfgPath, s.key, null);
        this.log(`Bereich ${s.key} entfernt`);
        this.initGlobal();
      }, `${s.key} entfernt`);
    },

    // ----- raw files -----
    get allFiles() {
      const s = new Set([this.cfgPath, ...this.ruleFiles.map((f) => f.path), ...(this.st?.sdFiles || []).map((f) => f.path), ...(this.st?.drafts || [])]);
      return [...s].filter(Boolean);
    },
    async openRaw(file) {
      if (!file) return;
      await this.run(async () => {
        const d = await api('GET', '/api/doc?file=' + encodeURIComponent(file));
        this.rawFile = file; this.rawText = d.raw; this.rawMeta = d; this.rawOpen = file;
      });
    },
    async saveRaw() {
      await this.run(async () => {
        this.rawMeta = await api('PUT', '/api/raw?file=' + encodeURIComponent(this.rawFile), this.rawText, true);
        this.log(`Datei direkt bearbeitet: ${this.rawFile}`);
        await this.reloadState(); await this.loadDocs();
      }, 'Datei gespeichert (noch nicht committet)');
    },

    // ----- changes / commit -----
    async loadDraft() {
      await this.run(async () => {
        this.draft = (await api('GET', '/api/draft')).files || [];
        this.commitResult = null;
        if (!this.commitMsg) this.commitMsg = this.defaultCommitMsg();
      });
    },
    defaultCommitMsg() {
      const uniq = [...new Set(this.changeLog)];
      if (!uniq.length) return 'Prometheus-Konfiguration aktualisiert';
      if (uniq.length === 1) return uniq[0];
      return `Prometheus-Konfiguration aktualisiert\n\n${uniq.map((l) => '- ' + l).join('\n')}`;
    },
    diffClass(line) {
      if (line.startsWith('+++') || line.startsWith('---')) return 'text-slate-500';
      if (line.startsWith('+')) return 'bg-emerald-50 text-emerald-800';
      if (line.startsWith('-')) return 'bg-rose-50 text-rose-800';
      if (line.startsWith('@@')) return 'text-sky-700 bg-sky-50';
      return 'text-slate-600';
    },
    async discard(file) {
      if (!confirm(file ? `Änderungen an ${file} verwerfen?` : 'ALLE Änderungen verwerfen?')) return;
      await this.run(async () => {
        await api('DELETE', '/api/draft' + (file ? '?file=' + encodeURIComponent(file) : ''));
        if (!file) { this.clearLog(); this.commitMsg = ''; }
        await this.refresh(); await this.loadDraft();
      }, 'Änderungen verworfen');
    },
    async validate() {
      this.validation = await this.run(() => api('POST', '/api/validate'));
    },
    async commit() {
      this.busy = true; this.commitResult = null;
      try {
        const r = await api('POST', '/api/commit', { message: this.commitMsg });
        this.commitResult = r.result; this.validation = r.validation;
        this.clearLog(); this.commitMsg = '';
        this.toast(r.result.prUrl ? 'Pull Request erstellt' : 'Commit gepusht');
        await this.refresh(); this.draft = [];
      } catch (e) {
        if (e.data?.validation) this.validation = e.data.validation;
        this.toast(e.message, 'err');
      } finally { this.busy = false; }
    },

    // ----- history -----
    async loadHistory() {
      await this.run(async () => {
        this.history = (await api('GET', '/api/history' + (this.historyFile ? '?file=' + encodeURIComponent(this.historyFile) : ''))).commits || [];
      });
    },
    fmtDate(s) { return s ? new Date(s).toLocaleString('de-DE') : ''; },

    // ----- settings -----
    async testSettings() {
      this.settingsTest = null;
      const r = await this.run(() => api('POST', '/api/settings/test', this.settingsForm));
      this.settingsTest = r ? { ok: true, msg: `Verbindung OK – Branch steht auf ${r.sha.slice(0, 10)}` } : { ok: false };
    },
    async saveSettings() {
      await this.run(async () => {
        await api('PUT', '/api/settings', this.settingsForm);
        await this.refresh();
        this.settingsForm = { ...this.st.settings, token: '' };
      }, 'Einstellungen gespeichert, Repository synchronisiert');
    },
  };
}
