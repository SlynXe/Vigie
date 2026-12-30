'use strict';

const $ = (s) => document.querySelector(s);
const main = $('#main');
const dialog = $('#dialog');
const tooltip = $('#tooltip');

let state = null;
let view = null;
let editing = false;
const chosen = sessionStorage.getItem('adresses');
let useLan = chosen ? chosen === 'lan' : isLanHost(location.hostname);

function el(tag, attrs, ...children) {
  const svg = tag.startsWith('svg:');
  const node = svg ? document.createElementNS('http://www.w3.org/2000/svg', tag.slice(4)) : document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v === true ? '' : v);
  }
  for (const c of children.flat(Infinity)) {
    if (c !== null && c !== undefined && c !== false) node.append(c);
  }
  return node;
}

async function api(method, url, body) {
  const headers = { 'X-Lang': LANG };
  const file = body instanceof Blob;
  if (method !== 'GET') headers['X-Vigie'] = '1';
  if (body !== undefined && !file) headers['Content-Type'] = 'application/json';
  const res = await fetch(url, { method, headers, body: body === undefined || file ? body : JSON.stringify(body) });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || t('Erreur {0}', res.status));
  return data;
}

const button = (text, onclick, extra = '', aria = null) => el('button', { type: 'button', class: ('btn ' + extra).trim(), 'aria-label': aria, onclick }, text);

const chain = async (done, next) => {
  await done;
  await next();
};

function every(ms, run) {
  const timer = setInterval(() => { if (!document.hidden && tooltip.hidden) run(); }, ms);
  return () => clearInterval(timer);
}

let flashTimer = null;
window.addEventListener('unhandledrejection', (e) => {
  e.preventDefault();
  const box = $('#flash');
  box.textContent = e.reason?.message || String(e.reason);
  box.hidden = false;
  clearTimeout(flashTimer);
  flashTimer = setTimeout(() => { box.hidden = true; }, 6000);
});

const num = (v, d = 1) => v.toLocaleString(LOCALE, { maximumFractionDigits: d });
const pct = (v) => (v === null || v === undefined ? '—' : num(v, v >= 99 && v < 100 ? 2 : 1) + ' %');
const gib = (b) => num(b / 2 ** 30, 1) + t(' Gio');
const bytes = (b) => (b >= 2 ** 30 ? gib(b) : num(b / 2 ** 20, b < 10 * 2 ** 20 ? 1 : 0) + t(' Mio'));
const rate = (b) => (b >= 1e6 ? num(b / 1e6, 1) + t(' Mo/s') : num(b / 1e3, b < 10e3 ? 1 : 0) + t(' Ko/s'));
const dateTime = (ts) => new Date(ts * 1000).toLocaleString(LOCALE, { dateStyle: 'short', timeStyle: 'short' });

function duration(s) {
  if (s < 60) return s + t(' s');
  if (s < 3600) return Math.floor(s / 60) + t(' min');
  if (s < 86400) return Math.floor(s / 3600) + t(' h ') + String(Math.floor((s % 3600) / 60)).padStart(2, '0');
  return Math.floor(s / 86400) + t(' j ') + Math.floor((s % 86400) / 3600) + t(' h');
}

const TYPES = { http: 'HTTP', tcp: t('Port TCP'), ping: 'Ping', docker: t('Conteneur Docker') };

function statusOf(m) {
  if (!m.enabled) return { key: 'off', icon: '❚❚', label: t('En pause') };
  if (m.status === 'down') return { key: 'down', icon: '✕', label: t('Hors ligne') };
  if (m.fails > 0) return { key: 'warn', icon: '!', label: t('À vérifier') };
  if (m.status === 'up') return { key: 'up', icon: '✓', label: t('En ligne') };
  return { key: 'off', icon: '…', label: t('En attente') };
}

function badge(st) {
  return el('span', { class: 'status status-' + st.key }, el('span', { class: 'status-icon', 'aria-hidden': 'true' }, st.icon), st.label);
}

function groupBy(list) {
  const groups = new Map();
  for (const item of list) {
    if (!groups.has(item.group)) groups.set(item.group, []);
    groups.get(item.group).push(item);
  }
  return groups;
}

function segmented(options, current, onPick) {
  const box = el('div', { class: 'segmented', role: 'group', 'aria-label': t('Période') });
  for (const [value, label] of options) {
    box.append(el('button', {
      type: 'button', 'aria-pressed': String(value === current),
      onclick: () => {
        for (const b of box.children) b.setAttribute('aria-pressed', 'false');
        box.children[options.findIndex((o) => o[0] === value)].setAttribute('aria-pressed', 'true');
        onPick(value);
      },
    }, label));
  }
  return box;
}

const RANGES = [['24h', t('24 h')], ['7j', t('7 j')], ['30j', t('30 j')], ['90j', t('90 j')]];

function openDialog(title, ...content) {
  dialog.replaceChildren(
    el('div', { class: 'dialog-head' }, el('h2', {}, title),
      button('✕', () => dialog.close(), 'icon-btn', t('Fermer'))),
    ...content);
  if (!dialog.open) dialog.showModal();
}

function field(label, control, help) {
  return el('label', { class: 'field' }, el('span', {}, label), control, help ? el('small', {}, help) : null);
}

function input(name, value, attrs = {}) {
  return el('input', { name, value: value ?? '', ...attrs });
}

function check(name, label, checked) {
  return el('label', { class: 'check' }, el('input', { type: 'checkbox', name, checked }), label);
}

function form(title, fields, submitLabel, onSubmit) {
  const error = el('p', { class: 'error', role: 'alert' });
  const submit = el('button', { type: 'submit', class: 'btn primary' }, submitLabel);
  const f = el('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      submit.disabled = true;
      error.textContent = '';
      try {
        await onSubmit(f.elements);
        dialog.close();
        await refresh(true);
      } catch (err) {
        error.textContent = err.message;
      }
      submit.disabled = false;
    },
  }, ...fields, error, el('div', { class: 'actions' }, submit));
  openDialog(title, f);
}

function confirmDelete(what, action, note = t('La suppression est définitive, historique compris.')) {
  form(t('Supprimer {0} ?', what), [el('p', {}, note)], t('Supprimer'), action);
}

function setupDialog() {
  const accept = check('accept', t('J’accepte la licence et les conditions'), false);
  accept.firstChild.required = true;
  const read = (href, label) => el('a', { href, target: '_blank', rel: 'noopener' }, label);
  form(t('Bienvenue'), [
    el('p', {}, t('Crée le compte qui pourra modifier cette installation. Le code d’installation est écrit dans les journaux de Vigie :')),
    el('pre', {}, 'docker compose logs vigie'),
    field(t('Code d’installation'), input('code', '', { required: true, autocomplete: 'off', placeholder: 'XXXX-XXXX' })),
    field(t('Nom d’utilisateur'), input('username', '', { autocomplete: 'username', required: true, maxlength: 40 })),
    field(t('Mot de passe (8 caractères au moins)'), input('password', '', { type: 'password', autocomplete: 'new-password', required: true, minlength: 8, maxlength: 72 })),
    check('remember', t('Se souvenir de moi'), false),
    el('p', { class: 'terms' }, t('Vigie est fournie « telle quelle », sans garantie et sans support. Tu l’utilises à tes risques. '),
      read('licence', t('Licence MIT')), ' · ', read('conditions', t('Conditions d’utilisation'))),
    accept,
  ], t('Créer le compte'), (f) => api('POST', 'api/setup', {
    code: f.code.value, username: f.username.value, password: f.password.value, remember: f.remember.checked, accept: f.accept.checked,
  }));
}

function loginDialog() {
  if (state && !state.hasUser) {
    setupDialog();
    return;
  }
  form(t('Se connecter'), [
    field(t('Nom d’utilisateur'), input('username', '', { autocomplete: 'username', required: true })),
    field(t('Mot de passe'), input('password', '', { type: 'password', autocomplete: 'current-password', required: true })),
    check('remember', t('Se souvenir de moi'), false),
  ], t('Se connecter'), (f) => api('POST', 'api/login', {
    username: f.username.value, password: f.password.value, remember: f.remember.checked,
  }));
}

async function logout() {
  await api('POST', 'api/logout', {});
  editing = false;
  await refresh(true);
}

const accountLabel = () => (state.hasUser ? t('Se connecter') : t('Créer le compte'));

$('#account').addEventListener('click', () => (state?.user ? (location.hash = '#/reglages') : loginDialog()));

function showTooltip(x, y, head, rows) {
  tooltip.replaceChildren(el('span', {}, head), ...rows.map((r) => {
    const key = el('i', {});
    if (r.color) key.style.background = r.color;
    return el('div', {}, key, el('strong', {}, r.value), el('span', {}, r.name));
  }));
  tooltip.hidden = false;
  const box = tooltip.getBoundingClientRect();
  tooltip.style.left = Math.max(8, Math.min(x + 12, window.innerWidth - box.width - 8)) + 'px';
  tooltip.style.top = Math.max(y - box.height - 10, 8) + 'px';
}

const hideTooltip = () => { tooltip.hidden = true; };

function cardForm(card = {}) {
  const groups = state.categories.filter(Boolean);
  const select = el('select', { name: 'monitorId' }, el('option', { value: '0' }, t('Aucune')),
    state.monitors.map((m) => el('option', { value: m.id, selected: m.id === card.monitorId }, m.name)));
  form(card.id ? t('Modifier la carte') : t('Ajouter une carte'), [
    field(t('Titre'), input('title', card.title, { required: true, maxlength: 80 })),
    field(t('Description'), input('description', card.description, { maxlength: 200 })),
    field(t('Groupe'), input('group', card.group, { list: 'card-groups', maxlength: 80 })),
    el('datalist', { id: 'card-groups' }, groups.map((g) => el('option', { value: g }))),
    field(t('Adresse sur le réseau local'), input('urlLan', card.urlLan, { type: 'url', placeholder: 'http://serveur.local:8080' })),
    field(t('Adresse Tailscale'), input('urlTs', card.urlTs, { type: 'url', placeholder: 'http://100.x.y.z:8080' })),
    field(t('Icône (adresse d’une image)'), input('icon', card.icon, { type: 'url' })),
    field(t('Sonde liée'), select, t('La carte affiche alors l’état de cette sonde.')),
  ], t('Enregistrer'), (f) => api(card.id ? 'PUT' : 'POST', card.id ? 'api/cards/' + card.id : 'api/cards', {
    title: f.title.value, description: f.description.value, group: f.group.value, pos: card.pos || 0,
    urlLan: f.urlLan.value, urlTs: f.urlTs.value, icon: f.icon.value, monitorId: Number(f.monitorId.value),
  }));
}

async function moveCard(card, delta) {
  const list = state.cards.filter((c) => c.group === card.group);
  const i = list.findIndex((c) => c.id === card.id), j = i + delta;
  if (j < 0 || j >= list.length) return;
  const ids = state.cards.map((c) => c.id);
  const a = ids.indexOf(card.id), b = ids.indexOf(list[j].id);
  [ids[a], ids[b]] = [ids[b], ids[a]];
  await api('POST', 'api/cards/order', { ids });
  await refresh(true);
}

function cardNode(card) {
  const letter = el('span', { class: 'card-icon letter', 'aria-hidden': 'true' }, card.title.slice(0, 1).toUpperCase());
  let icon = letter;
  if (card.icon) {
    icon = el('img', { class: 'card-icon', src: card.icon, alt: '', referrerpolicy: 'no-referrer' });
    icon.addEventListener('error', () => icon.replaceWith(letter));
  }
  return el('article', { class: 'card', 'data-monitor': card.monitorId || null }, icon,
    el('div', { class: 'card-body' },
      el('h3', {}, el('a', { href: pickURL(card, useLan) || null, target: '_blank', rel: 'noopener', class: 'stretched' }, card.title)),
      card.description ? el('p', {}, card.description) : null,
      el('span', { class: 'card-state', hidden: true }),
      editing ? el('div', { class: 'card-edit' },
        button('←', () => moveCard(card, -1), 'icon-btn', t('Déplacer avant')),
        button('→', () => moveCard(card, 1), 'icon-btn', t('Déplacer après')),
        button(t('Modifier'), () => cardForm(card)),
        button(t('Supprimer'), () => confirmDelete(t('la carte « {0} »', card.title), () => api('DELETE', 'api/cards/' + card.id)), 'danger'),
      ) : null),
    card.monitorId ? el('span', { class: 'card-dot', role: 'img' }) : null);
}

function updateCardState(node, m) {
  const status = statusOf(m);
  const dot = node.querySelector('.card-dot');
  dot.className = 'card-dot status-' + status.key;
  dot.title = status.label;
  dot.setAttribute('aria-label', status.label);
  const text = node.querySelector('.card-state');
  text.hidden = status.key === 'up';
  text.textContent = status.label;
  text.className = 'card-state status-' + status.key;
  node.classList.toggle('is-down', status.key === 'down');
}

function meter(percent, kind = 'meter') {
  const fill = el('span', {});
  fill.style.width = Math.min(Math.max(percent || 0, 0), 100) + '%';
  return el('span', { class: kind, 'data-level': percent >= 90 ? 'high' : percent >= 75 ? 'mid' : '' }, fill);
}

const valueCell = (value, percent, title) => el('td', { title },
  el('span', { class: 'sysvalue' }, value, percent === undefined ? null : meter(percent)));

const ICONS = {
  host: 'M4 5h16v6H4zM4 13h16v6H4zM7 8h.01M7 16h.01',
  cpu: 'M7 7h10v10H7zM10 3v4M14 3v4M10 17v4M14 17v4M3 10h4M3 14h4M17 10h4M17 14h4',
  ram: 'M3 8h18v9H3zM7 11v3M11 11v3M15 11v3M6 17v2M12 17v2M18 17v2',
  disk: 'M4 13h16v6H4zM4 13l3-8h10l3 8M8 16h.01',
  load: 'M7 3h10M7 21h10M8 3c0 5 8 7 8 9s-8 4-8 9M16 3c0 5-8 7-8 9s8 4 8 9',
  net: 'M4 5h16v10H4zM9 19h6M12 15v4',
  temp: 'M10 14V5a2 2 0 014 0v9a4 4 0 11-4 0z',
  battery: 'M7 6h10v15H7zM10 3h4v3h-4z',
  uptime: 'M12 21a9 9 0 100-18 9 9 0 000 18zM12 7v5l3 2',
};

function systemsTable() {
  const columns = [['host', t('Système')], ['cpu', 'CPU'], ['ram', t('Mémoire')], ['disk', t('Disque')], ['load', t('Charge moy.')],
    ['net', t('Réseau')], ['temp', t('Temp.')], ['battery', t('Batterie')], ['uptime', t('Allumé depuis')]];
  const body = el('tbody', {});
  const node = el('div', { class: 'systems' }, el('table', {},
    el('thead', {}, el('tr', {}, columns.map(([icon, label]) => el('th', { scope: 'col' },
      el('span', {}, el('svg:svg', { viewBox: '0 0 24 24', 'aria-hidden': 'true' }, el('svg:path', { d: ICONS[icon] })), label))))),
    body));
  const open = (id) => {
    sessionStorage.setItem('systeme', id);
    location.hash = '#/systeme';
  };
  const row = (sys) => {
    const s = sys.sample;
    const name = el('th', { scope: 'row' }, el('button', { type: 'button', 'data-system': sys.id },
      el('span', { class: sys.online ? 'dot-up' : 'dot-down', 'aria-hidden': 'true' }), sys.name));
    const line = (...cells) => el('tr', { onclick: () => open(sys.id) }, name, cells);
    if (!sys.online || !s) {
      return line(el('td', { colspan: columns.length - 1, class: 'muted' },
        sys.lastSeen ? t('Hors ligne depuis {0}', duration(Math.max(0, state.now - sys.lastSeen))) : t('En attente de son agent')));
    }
    return line(
      valueCell(num(s.cpu, 1) + ' %', s.cpu),
      valueCell(num(s.ram, 1) + ' %', s.ram, t('{0} sur {1}', gib(s.ramUsed), gib(s.ramTotal))),
      valueCell(num(s.disk, 1) + ' %', s.disk, t('{0} sur {1}', gib(s.diskUsed), gib(s.diskTotal))),
      valueCell([s.load, s.load5, s.load15].map((v) => num(v, 2)).join('  '), undefined, t('Sur 1, 5 et 15 minutes')),
      valueCell(s.netRx === null ? '—' : rate(s.netRx + s.netTx), undefined,
        s.netRx === null ? null : t('Reçu {0}, envoyé {1}', rate(s.netRx), rate(s.netTx))),
      valueCell(s.temp === null ? '—' : num(s.temp, 0) + ' °C'),
      valueCell(s.battery === null ? '—' : s.battery + ' %' + (s.onBattery ? ' ⚠' : ''), undefined,
        s.battery === null ? null : s.onBattery ? t('Coupure de courant : sur batterie') : t('Sur secteur')),
      valueCell(duration(s.uptime)));
  };
  return {
    node,
    update() {
      const focused = document.activeElement?.dataset?.system;
      body.replaceChildren(...state.systems.map(row));
      if (focused) body.querySelector(`[data-system="${focused}"]`)?.focus({ preventScroll: true });
    },
  };
}

const GAME_STATES = {
  running: [t('En marche'), 'up'], offline: [t('Arrêté'), 'off'], starting: [t('Démarrage'), 'warn'], stopping: [t('Arrêt en cours'), 'warn'],
  suspended: [t('Suspendu'), 'down'], installing: [t('Installation'), 'warn'], failed: [t('Installation échouée'), 'down'],
  restoring: [t('Restauration'), 'warn'], transferring: [t('Transfert'), 'warn'], maintenance: [t('Maintenance'), 'warn'], unknown: [t('Inconnu'), 'off'],
};

function gamesTable() {
  const columns = [t('Serveur'), t('État'), 'CPU', t('Mémoire'), t('Disque'), t('Allumé depuis'), t('Adresse')];
  const head = el('tr', {}, columns.map((label) => el('th', { scope: 'col' }, label)));
  const body = el('tbody', {});
  const problem = el('p', { class: 'error', role: 'status', hidden: true });
  const title = el('h2', {});
  const node = el('section', {}, title, problem,
    el('div', { class: 'systems games' }, el('table', {}, el('thead', {}, head), body)));
  const used = (value, limit) => valueCell(bytes(value), limit ? (100 * value) / limit : undefined,
    limit ? t('{0} sur {1}', bytes(value), bytes(limit)) : t('Sans limite'));
  const row = (g) => {
    const [label, tone] = GAME_STATES[g.state] || GAME_STATES.unknown;
    const live = g.measured && g.state !== 'offline';
    return el('tr', {},
      el('th', { scope: 'row', title: g.node }, g.link ? el('a', { href: g.link, target: '_blank', rel: 'noopener' }, g.name) : g.name),
      valueCell([el('span', { class: 'dot-' + tone, 'aria-hidden': 'true' }), label]),
      live ? valueCell(num(g.cpu, 1) + ' %', g.cpuLimit ? (100 * g.cpu) / g.cpuLimit : undefined,
        g.cpuLimit ? t('Limite : {0} %', g.cpuLimit) : t('Sans limite')) : valueCell('—'),
      live ? used(g.memory, g.memoryLimit) : valueCell('—'),
      g.measured ? used(g.disk, g.diskLimit) : valueCell('—'),
      valueCell(live && g.uptime ? duration(g.uptime) : '—'),
      el('td', { class: 'address' }, g.address || '—'));
  };
  return {
    node,
    update(games, name) {
      title.textContent = name;
      problem.hidden = !games.error;
      problem.textContent = games.error;
      head.lastChild.hidden = !state.user;
      body.replaceChildren(...games.servers.map(row));
      for (const tr of body.children) tr.lastChild.hidden = !state.user;
      if (!games.servers.length && !games.error) {
        body.append(el('tr', {}, el('td', { colspan: columns.length, class: 'muted' },
          games.loading ? t('Lecture du panel…') : t('Aucun serveur sur ce compte.'))));
      }
    },
  };
}

function gamesSection() {
  const node = el('div', {});
  let tables = [];
  return {
    node,
    update(games) {
      const panels = games ? games.panels : [];
      if (tables.length !== panels.length) {
        tables = panels.map(gamesTable);
        node.replaceChildren(...tables.map((table) => table.node));
      }
      panels.forEach((p, i) => tables[i].update(p, panels.length > 1 ? p.name : t('Serveurs de jeu')));
    },
  };
}

function sparkline(times, values) {
  const known = values ? values.filter((v) => v !== null) : [];
  if (known.length < 2) return el('span', { class: 'muted' }, '—');
  const W = 120, H = 28, top = Math.max(...known) * 1.2 || 1;
  const first = times[0], span = times[times.length - 1] - first || 1;
  const points = [];
  values.forEach((v, i) => {
    if (v !== null) points.push([((times[i] - first) / span) * W, H - 1 - (v / top) * (H - 2)]);
  });
  const line = points.map((p, i) => (i ? 'L' : 'M') + p[0].toFixed(1) + ' ' + p[1].toFixed(1)).join('');
  const label = t('Dernière heure : de {0} à {1}', bytes(Math.min(...known)), bytes(Math.max(...known)));
  return el('svg:svg', { viewBox: `0 0 ${W} ${H}`, class: 'spark', role: 'img', 'aria-label': label },
    el('svg:title', {}, label),
    el('svg:path', { d: `${line}L${points[points.length - 1][0].toFixed(1)} ${H}L${points[0][0].toFixed(1)} ${H}Z`, class: 'spark-area' }),
    el('svg:path', { d: line, class: 'spark-line' }));
}

const dockerSystems = () => state.systems.filter((s) => (s.id === 0 ? state.docker || state.units : s.docker));

const isUnit = (name) => name.endsWith('.service');
const shownName = (s) => s.label || (isUnit(s.name) ? s.name.slice(0, -8) : s.name);

function aliasForm(service) {
  const label = input('label', service.label || '', { maxlength: 60, placeholder: shownName({ name: service.name }) });
  form(isUnit(service.name) ? t('Renommer le service') : t('Renommer le conteneur'), [
    el('p', { class: 'muted' }, service.name),
    field(t('Nom affiché dans Vigie'), label, t('Laisse vide pour revenir au nom d’origine. Docker n’est pas modifié.')),
  ], t('Enregistrer'), () => save({ alias: { name: service.name, label: label.value } }));
}

function servicesPanel() {
  const columns = [
    { key: 'name', label: t('Service'), value: (s) => shownName(s).toLowerCase() },
    { key: 'cpu', label: 'CPU', value: (s) => s.cpu ?? -1 },
    { key: 'mem', label: t('Mémoire'), value: (s) => s.mem },
    { key: 'net', label: t('Réseau'), value: (s) => (s.rx === null ? -1 : s.rx + s.tx) },
  ];
  let sort = 'mem', ascending = false;
  let data = null, history = { t: [], list: [] }, historyAt = 0, busy = false, stale = false;
  let system = Number(sessionStorage.getItem('conso-systeme') || 0);
  const picker = el('select', { class: 'period', 'aria-label': t('Machine'), onchange: (e) => {
    system = Number(e.target.value);
    sessionStorage.setItem('conso-systeme', system);
    mode = 'view';
    picked.clear();
    reload();
  } });
  const search = el('input', { type: 'search', class: 'filter search', placeholder: t('Chercher…'), 'aria-label': t('Chercher un service'), oninput: () => draw() });
  let mode = 'view';
  const picked = new Set();
  const tools = el('div', { class: 'tools' });
  const enter = (next) => {
    mode = next;
    picked.clear();
    draw();
  };
  const apply = async (hidden) => {
    await save({ hide: { system, names: [...picked], hidden } });
    mode = 'view';
    picked.clear();
    await reload();
  };
  const pickerRow = el('div', { class: 'toolbar' }, picker, search, tools);
  const choose = () => {
    const options = dockerSystems();
    if (options.length && !options.some((s) => s.id === system)) {
      system = options[0].id;
      historyAt = 0;
    }
    const signature = options.map((s) => s.id + s.name).join() + system;
    picker.hidden = options.length < 2;
    if (picker.dataset.signature === signature) return;
    picker.dataset.signature = signature;
    picker.replaceChildren(...options.map((s) => el('option', { value: s.id, selected: s.id === system }, s.name)));
  };
  const summary = el('div', { class: 'summary' }, el('p', { class: 'muted' }, t('Mesure en cours…')));
  const body = el('tbody', {});
  const headers = columns.map((c) => el('th', { class: 'col-' + c.key, scope: 'col' },
    el('button', { type: 'button', onclick: () => {
      ascending = sort === c.key ? !ascending : c.key === 'name';
      sort = c.key;
      draw();
    } }, c.label)));
  const table = el('table', { class: 'services' },
    el('thead', {}, el('tr', {}, headers, el('th', { class: 'col-spark', scope: 'col' }, t('Mémoire, 1 h')))), body);
  const node = el('div', {}, pickerRow, summary, el('section', { class: 'panel services-panel' }, table));

  const stat = (label, value, detail) => el('div', { class: 'panel' }, el('small', {}, label), el('strong', {}, value), el('span', {}, detail));

  function drawTools(hiddenCount) {
    if (!state.user) {
      tools.replaceChildren();
      return;
    }
    const act = (label, hidden) => {
      const go = button(label, () => apply(hidden), 'primary');
      go.disabled = !picked.size;
      return go;
    };
    if (mode === 'hide') tools.replaceChildren(act(t('Masquer la sélection ({0})', picked.size), true), button(t('Annuler'), () => enter('view')));
    else if (mode === 'hidden') tools.replaceChildren(act(t('Réafficher la sélection ({0})', picked.size), false), button(t('Revenir'), () => enter('view')));
    else {
      tools.replaceChildren(...[button(t('Masquer…'), () => enter('hide')),
        hiddenCount ? button(t('Voir ce qui est caché ({0})', hiddenCount), () => enter('hidden')) : null].filter(Boolean));
    }
  }

  function draw() {
    if (!data) return;
    const hiddenCount = data.services.filter((s) => s.hidden).length;
    if (mode === 'hidden' && !hiddenCount) mode = 'view';
    drawTools(hiddenCount);
    const list = data.services.filter((s) => !s.hidden);
    const listed = mode === 'hidden' ? data.services.filter((s) => s.hidden) : list;
    const used = list.reduce((a, s) => a + s.mem, 0);
    const cpu = list.reduce((a, s) => a + (s.cpu || 0), 0);
    const rx = list.reduce((a, s) => a + (s.rx || 0), 0), tx = list.reduce((a, s) => a + (s.tx || 0), 0);
    const units = list.filter((s) => isUnit(s.name));
    const unitMem = units.reduce((a, s) => a + s.mem, 0);
    const machine = state.systems.find((s) => s.id === system)?.sample;
    const total = machine ? machine.ramUsed : used;
    const inList = (value) => '\n' + t('Dans la liste : {0}', value);
    const memory = [t('de {0}, soit {1} %', gib(data.ramTotal), num((100 * total) / (data.ramTotal || 1), 1)) + (machine ? inList(bytes(used)) : ''),
      units.length ? t('Docker {0} · services {1}', bytes(used - unitMem), bytes(unitMem)) : null].filter(Boolean).join('\n');
    const measured = machine && machine.netRx !== null;
    const down = measured ? machine.netRx : rx, up = measured ? machine.netTx : tx;
    summary.replaceChildren(
      stat(t('Services en marche'), String(list.length), units.length ? t('Conteneurs : {0} · services : {1}', list.length - units.length, units.length) : t('conteneurs Docker')),
      stat(t('Mémoire utilisée'), bytes(total), memory),
      stat('CPU', num(machine ? machine.cpu : cpu, 1) + ' %', t('de toute la machine') + (machine ? inList(num(cpu, 1) + ' %') : '')),
      stat(t('Réseau'), rate(down + up), `↓ ${rate(down)}   ↑ ${rate(up)}` + (measured ? inList(rate(rx + tx)) : '')));

    const column = columns.find((c) => c.key === sort);
    const wanted = search.value.trim().toLowerCase();
    const sorted = listed.filter((s) => !wanted || (shownName(s) + ' ' + s.name).toLowerCase().includes(wanted)).sort((a, b) => {
      const x = column.value(a), y = column.value(b);
      return (x > y ? 1 : x < y ? -1 : 0) * (ascending ? 1 : -1);
    });
    headers.forEach((th, i) => {
      th.setAttribute('aria-sort', columns[i].key === sort ? (ascending ? 'ascending' : 'descending') : 'none');
    });
    const biggest = Math.max(1, ...listed.map((s) => s.mem));
    body.replaceChildren(...sorted.map((s) => {
      const past = history.list.find((c) => c.name === s.name);
      return el('tr', { title: t('{0} consomme {1} de {2}', shownName(s), bytes(s.mem), gib(data.ramTotal)) },
        el('th', { class: 'col-name', scope: 'row', title: s.label || isUnit(s.name) ? s.name : null },
          mode === 'view' ? null : el('input', { type: 'checkbox', class: 'pick', checked: picked.has(s.name), 'aria-label': t('Choisir {0}', shownName(s)),
            onchange: (e) => {
              if (e.target.checked) picked.add(s.name);
              else picked.delete(s.name);
              drawTools(hiddenCount);
            } }),
          el('span', { class: 'dot-up', 'aria-hidden': 'true' }), shownName(s),
          el('span', { class: 'tag' }, isUnit(s.name) ? t('service') : 'docker'),
          state.user ? el('button', { type: 'button', class: 'rename', title: t('Renommer'), 'aria-label': t('Renommer {0}', shownName(s)), onclick: () => aliasForm(s) }, '✎') : null),
        el('td', { class: 'col-cpu' }, s.cpu === null ? '—' : num(s.cpu, 1) + ' %'),
        el('td', { class: 'col-mem' }, el('div', {}, el('span', {}, bytes(s.mem)), meter((100 * s.mem) / biggest, 'bar'))),
        el('td', { class: 'col-net' }, s.rx === null ? el('span', { class: 'muted', title: isUnit(s.name) ? t('Le réseau n’est pas mesuré pour un service') : t('Partage le réseau de la machine ou n’en a pas') }, '—') : `↓ ${rate(s.rx)}   ↑ ${rate(s.tx)}`),
        el('td', { class: 'col-spark' }, sparkline(history.t, past?.mem)));
    }));
    if (!sorted.length) body.append(el('tr', {}, el('td', { colspan: 5, class: 'muted' }, wanted ? t('Rien ne correspond.') : t('Rien à afficher ici : tout est masqué ou coupé dans les réglages.'))));
  }

  async function load() {
    choose();
    if (busy) return;
    busy = true;
    do {
      if (stale) historyAt = 0;
      stale = false;
      try {
        if (Date.now() - historyAt > 60000) {
          history = (await api('GET', 'api/system/history?range=1h&system=' + system)).containers;
          historyAt = Date.now();
        }
        data = await api('GET', 'api/services?system=' + system);
        draw();
      } catch (err) {
        summary.replaceChildren(el('p', { class: 'error' }, err.message));
      }
    } while (stale);
    busy = false;
  }

  function reload() {
    stale = true;
    return load();
  }
  return { node, load };
}

function hero() {
  const time = el('time', {});
  const date = el('small', {});
  const tick = () => {
    const now = new Date();
    time.textContent = now.toLocaleTimeString(LOCALE, { hour: '2-digit', minute: '2-digit' });
    date.textContent = now.toLocaleDateString(LOCALE, { weekday: 'long', day: 'numeric', month: 'long' });
  };
  tick();
  const timer = setInterval(tick, 5000);
  return {
    node: el('div', { class: 'hero' }, el('h1', {}), el('span', { class: 'rule' }), el('div', {}, time, date)),
    close: () => clearInterval(timer),
  };
}

async function category(action, values) {
  await api('POST', 'api/categories', { action, ...values });
  await refresh(true);
}

function categoryForm(current) {
  const name = input('name', current, { required: true, maxlength: 80 });
  form(current === undefined ? t('Ajouter une catégorie') : t('Renommer la catégorie'), [field(t('Nom'), name)], t('Enregistrer'),
    () => api('POST', 'api/categories', current === undefined ? { action: 'add', name: name.value } : { action: 'rename', name: current, to: name.value }));
}

function categorySection(name, cards, index, total) {
  const label = name || t('Services');
  const tool = (text, aria, onclick, extra = '') => button(text, onclick, 'icon-btn ' + extra, aria);
  return el('section', {},
    el('div', { class: 'category-head' },
      el('h2', {}, label + (state.ui.hiddenGroups.includes(name) ? t(' (masqué)') : '')),
      editing ? el('div', { class: 'category-tools' },
        index > 0 ? tool('↑', t('Monter {0}', label), () => category('move', { name, delta: -1 })) : null,
        index < total - 1 ? tool('↓', t('Descendre {0}', label), () => category('move', { name, delta: 1 })) : null,
        name ? tool(t('Renommer'), t('Renommer {0}', label), () => categoryForm(name)) : null,
        name ? tool(t('Supprimer'), t('Supprimer') + ' ' + label, () => confirmDelete(t('la catégorie « {0} »', name),
          () => api('POST', 'api/categories', { action: 'delete', name }),
          t('Ses cartes sont conservées et passent dans « Services ».')), 'danger') : null,
        tool(t('+ Carte'), t('Ajouter une carte dans {0}', label), () => cardForm({ group: name }))) : null),
    el('div', { class: 'cards' }, cards.map(cardNode)));
}

function homeView() {
  const head = hero();
  const banner = el('a', { class: 'banner', href: '#/surveillance', hidden: true });
  const table = systemsTable();
  const title = el('h2', {});
  const system = el('div', {}, title, table.node);
  const grid = el('div', {});
  const games = gamesSection();
  let signature = '';
  const search = el('input', { type: 'search', class: 'filter search', placeholder: t('Chercher un service…  ( / )'), 'aria-label': t('Chercher un service'), oninput: () => sift() });
  const searchRow = el('div', { class: 'toolbar' }, search);
  const sift = () => {
    const wanted = editing ? '' : search.value.trim().toLowerCase();
    for (const card of grid.querySelectorAll('.card')) card.hidden = !!wanted && !card.textContent.toLowerCase().includes(wanted);
    for (const section of grid.querySelectorAll('section')) section.hidden = !!wanted && !section.querySelector('.card:not([hidden])');
  };
  main.replaceChildren(head.node, banner, system, games.node, searchRow, grid);
  return {
    close: head.close,
    update() {
      const down = state.monitors.filter((m) => m.enabled && m.status === 'down');
      banner.hidden = !down.length;
      banner.replaceChildren(el('span', { class: 'status-icon', 'aria-hidden': 'true' }, '✕'),
        (down.length > 1 ? t('{0} sondes hors ligne : ', down.length) : t('Hors ligne : ')) + down.map((m) => m.name).join(', '));
      const ui = state.ui;
      head.node.hidden = !ui.hero;
      head.node.querySelector('h1').textContent = ui.title;
      system.hidden = !ui.system;
      title.textContent = state.systems.length > 1 ? t('Systèmes') : t('État du système');
      table.update();
      games.update(state.games);
      const next = JSON.stringify([state.cards, state.categories, state.user, editing, useLan, ui.hiddenGroups]);
      if (next !== signature) {
        signature = next;
        const byGroup = groupBy(state.cards);
        const names = state.categories.filter((name) => editing || (byGroup.has(name) && !ui.hiddenGroups.includes(name)));
        const toolbar = state.user ? el('div', { class: 'toolbar' },
          button(editing ? t('Terminer') : t('Modifier l’accueil'), () => { editing = !editing; view.update(); }),
          editing ? button(t('Ajouter une carte'), () => cardForm(), 'primary') : null,
          editing ? button(t('Ajouter une catégorie'), () => categoryForm()) : null) : null;
        grid.replaceChildren(...[...names.map((name, i) => categorySection(name, byGroup.get(name) || [], i, names.length)), toolbar].filter(Boolean));
        if (!state.cards.length && !editing) grid.prepend(el('p', { class: 'empty' }, t('Aucune carte pour le moment.')));
      }
      searchRow.hidden = editing || state.cards.length < 6;
      if (searchRow.hidden) search.value = '';
      sift();
      for (const node of grid.querySelectorAll('[data-monitor]')) {
        const m = state.monitors.find((x) => x.id === Number(node.dataset.monitor));
        if (m) updateCardState(node, m);
      }
    },
  };
}

function monitorForm(m = null) {
  const v = m || { type: 'http', interval: 60, timeout: 10, retries: 2, retryInterval: 60, codes: '200-299', enabled: true, alerts: true };
  const groups = [...new Set(state.monitors.map((x) => x.group).filter(Boolean))];
  const hints = { http: 'https://exemple.fr', tcp: t('hôte:port'), ping: t('nom d’hôte ou adresse IP'), docker: t('nom du conteneur') };
  const target = input('target', v.target, { required: true, maxlength: 500 });
  const httpOnly = el('div', {}, field(t('Codes HTTP acceptés'), input('codes', v.codes), t('Exemple : 200-299,401')),
    field(t('Adresse directe (facultatif)'), input('connect', v.connect, { maxlength: 200, placeholder: '100.64.0.2' }),
      t('Vigie contacte cette adresse sans passer par le DNS, en gardant le nom du site. Derrière Cloudflare, la page est testée sans y compter comme visite.')),
    check('ignoreTls', t('Ne pas vérifier le certificat HTTPS'), v.ignoreTls));
  const known = state.addresses || [];
  const shortcuts = el('div', { class: 'shortcuts' }, el('small', {}, t('Raccourcis')), known.map((a) => button(`${a.name} · ${a.address}`, () => {
    if (type.value === 'ping') target.value = a.address;
    else {
      const port = /:(\d+)\/?$/.exec(target.value)?.[1] || '443';
      target.value = (a.address.includes(':') ? `[${a.address}]` : a.address) + ':' + port;
    }
  })));
  const machines = state.systems.filter((s) => (s.id === 0 ? state.docker : s.docker) || s.id === v.system);
  const names = el('datalist', { id: 'container-names' });
  const machine = el('select', { name: 'system', onchange: () => listNames() },
    machines.map((s) => el('option', { value: s.id, selected: s.id === (v.system || 0) }, s.name)));
  const machineField = field(t('Machine'), machine);
  const listNames = async () => {
    try {
      const found = await api('GET', 'api/containers?system=' + (machine.value || 0));
      names.replaceChildren(...found.names.map((n) => el('option', { value: n })));
    } catch {
      names.replaceChildren();
    }
  };
  const sync = (kind) => {
    machineField.hidden = kind !== 'docker' || machines.length < 2;
    if (kind === 'docker') {
      target.setAttribute('list', 'container-names');
      listNames();
    } else target.removeAttribute('list');
    target.placeholder = hints[kind];
    httpOnly.hidden = kind !== 'http';
    shortcuts.hidden = !known.length || (kind !== 'tcp' && kind !== 'ping');
  };
  const type = el('select', { name: 'type', onchange: (e) => sync(e.target.value) },
    Object.entries(TYPES).filter(([k]) => k !== 'docker' || machines.length || v.type === 'docker').map(([k, label]) => el('option', { value: k, selected: k === v.type }, label)));
  sync(v.type);
  const number = (name, min, max) => input(name, v[name], { type: 'number', min, max, required: true });
  form(m ? t('Modifier la sonde') : t('Ajouter une sonde'), [
    field(t('Nom'), input('name', v.name, { required: true, maxlength: 80 })),
    field(t('Type'), type),
    machineField,
    field(t('Cible'), target),
    names,
    shortcuts,
    field(t('Groupe'), input('group', v.group, { list: 'monitor-groups', maxlength: 80 })),
    el('datalist', { id: 'monitor-groups' }, groups.map((g) => el('option', { value: g }))),
    el('div', { class: 'row' }, field(t('Intervalle (s)'), number('interval', 10, 86400)), field(t('Délai maximum (s)'), number('timeout', 1, 120))),
    el('div', { class: 'row' }, field(t('Nouveaux essais'), number('retries', 0, 10)), field(t('Entre deux essais (s)'), number('retryInterval', 10, 3600))),
    httpOnly,
    check('enabled', t('Sonde active'), v.enabled),
    check('alerts', t('Envoyer des alertes'), v.alerts),
  ], t('Enregistrer'), (f) => api(m ? 'PUT' : 'POST', m ? 'api/monitors/' + m.id : 'api/monitors', {
    name: f.name.value, type: f.type.value, target: f.target.value, group: f.group.value, pos: v.pos || 0,
    interval: +f.interval.value, timeout: +f.timeout.value, retries: +f.retries.value, retryInterval: +f.retryInterval.value,
    codes: f.codes.value, connect: f.connect.value, system: +(machine.value || 0), ignoreTls: f.ignoreTls.checked, enabled: f.enabled.checked, alerts: f.alerts.checked,
  }));
}

const EVENTS = {
  battery: [t('Coupure de courant'), t('Courant revenu')], disk: [t('Disque plein'), t('Disque normal')],
  temp: [t('Surchauffe'), t('Température normale')], offline: [t('Injoignable'), t('De retour')], cert: [t('Certificat'), t('Renouvelé')],
  game: [t('Arrêté'), t('Relancé')], update: [t('Mise à jour'), t('Mise à jour')],
};

function eventRow(e, withName) {
  const up = e.status === 'up' || e.status === 'info';
  const words = EVENTS[e.type] || [t('Hors ligne'), t('De retour')];
  const notify = { sent: t('Envoyée'), pending: t('En attente'), skipped: t('Non envoyée'), failed: t('Échec d’envoi') }[e.notify];
  return el('tr', {}, el('td', {}, dateTime(e.ts)), withName ? el('td', {}, e.name) : null,
    el('td', {}, badge(up ? { key: 'up', icon: '✓', label: words[1] } : { key: 'down', icon: '✕', label: words[0] })),
    el('td', {}, up && e.duration && e.type !== 'cert' ? e.message + t(' · pendant ') + duration(e.duration) : e.message),
    el('td', {}, notify));
}

function eventTable(events, withName) {
  if (!events.length) return el('p', { class: 'empty' }, t('Aucune alerte enregistrée.'));
  return el('div', { class: 'scroll' }, el('table', {},
    el('thead', {}, el('tr', {}, el('th', {}, t('Date')), withName ? el('th', {}, t('Quoi')) : null, el('th', {}, t('État')), el('th', {}, t('Raison')), el('th', {}, t('Alerte')))),
    el('tbody', {}, events.map((e) => eventRow(e, withName)))));
}

const certDays = (m) => Math.floor((m.certExpiry - state.now) / 86400);
const certSoon = (m) => m.certExpiry && !m.ignoreTls && certDays(m) < state.certDays;

function monitorDetail(id) {
  let range = '24h';
  const info = el('p', { class: 'muted' });
  const chartBox = el('div', {});
  const actions = el('div', { class: 'toolbar' });
  const events = el('div', {});
  const node = el('div', { class: 'detail' },
    el('div', { class: 'toolbar' }, segmented(RANGES, range, (r) => { range = r; load(); })),
    info, el('h4', {}, t('Temps de réponse '), el('span', { class: 'legend' }, el('span', { class: 'failkey' }), t('échec'))),
    chartBox, actions, el('h4', {}, t('Dernières pannes')), events);

  async function load() {
    try {
      const [h, ev] = await Promise.all([api('GET', `api/monitors/${id}/history?range=${range}`), api('GET', 'api/events?monitor=' + id)]);
      const m = state.monitors.find((x) => x.id === id);
      if (!m) return;
      const certificate = m.certExpiry ? t(' · certificat valable jusqu’au {0} ({1} j)', new Date(m.certExpiry * 1000).toLocaleDateString(LOCALE), certDays(m)) : '';
      info.textContent = t('Disponibilité sur la période : {0} · {1} · {2} · dernier message : {3}', pct(h.uptime), TYPES[m.type], m.target, m.lastMsg || '—') + certificate;
      areaChart(chartBox, {
        times: h.points.map((p) => p.t), from: h.from, to: h.to, step: h.step, title: t('Temps de réponse'),
        series: [{ name: t('Temps de réponse'), color: COLORS[0], values: h.points.map((p) => p.ms) }],
        fails: h.points.map((p) => p.fails), fmt: (v) => num(v, v < 10 ? 1 : 0) + ' ms',
      });
      events.replaceChildren(eventTable(ev.slice(0, 10), false));
    } catch (err) {
      info.textContent = err.message;
    }
  }

  function update(m) {
    const signature = JSON.stringify([state.user, m.enabled]);
    if (actions.dataset.signature === signature) return;
    actions.dataset.signature = signature;
    actions.replaceChildren();
    if (!state.user) return;
    const current = () => state.monitors.find((x) => x.id === id);
    const test = async () => {
      await api('POST', `api/monitors/${id}/check`, {});
      setTimeout(() => { refresh(true); load(); }, 1500);
    };
    const flip = () => {
      const c = current();
      return chain(api('PUT', 'api/monitors/' + id, { ...c, enabled: !c.enabled, beats: undefined }), () => refresh(true));
    };
    actions.append(
      button(t('Tester maintenant'), test),
      button(t('Modifier'), () => monitorForm(current())),
      button(m.enabled ? t('Mettre en pause') : t('Reprendre'), flip),
      button(t('Supprimer'), () => confirmDelete(t('la sonde « {0} »', current().name), () => api('DELETE', 'api/monitors/' + id)), 'danger'));
  }

  return { id, node, load, update };
}

function beatsNode(beats) {
  const box = el('span', { class: 'beats', 'aria-hidden': 'true' });
  for (let i = beats.length; i < 40; i++) box.append(el('i', { class: 'none' }));
  for (const b of beats) {
    box.append(el('i', { class: b.ok ? 'up' : 'down', title: dateTime(b.t) + (b.ok ? ` · ${b.ms} ms` : t(' · échec')) }));
  }
  return box;
}

function monitorsView() {
  let tab = sessionStorage.getItem('onglet') === 'conso' ? 'conso' : 'sondes';
  const tabs = segmented([['sondes', t('Sondes')], ['conso', t('Consommation')]], tab, (v) => {
    tab = v;
    sessionStorage.setItem('onglet', v);
    update();
  });
  tabs.setAttribute('aria-label', t('Vue'));
  const services = servicesPanel();
  const head = el('div', { class: 'toolbar' });
  const list = el('div', {});
  let detail = null;
  main.replaceChildren(el('h1', {}, t('Surveillance')), el('div', { class: 'toolbar' }, tabs), head, list, services.node);

  function openDetail(id) {
    detail = detail && detail.id === id ? null : monitorDetail(id);
    update();
    if (detail) detail.load();
  }

  function update() {
    const available = dockerSystems().length > 0;
    const shown = available ? tab : 'sondes';
    tabs.parentElement.hidden = !available;
    services.node.hidden = shown !== 'conso';
    head.hidden = list.hidden = shown !== 'sondes';
    if (shown === 'conso') {
      services.load();
      return;
    }
    const up = state.monitors.filter((m) => m.enabled && m.status === 'up').length;
    head.replaceChildren(el('span', { class: 'muted grow' }, t('{0} sondes, {1} en ligne', state.monitors.length, up)),
      ...(state.user ? [button(t('Ajouter une sonde'), () => monitorForm(), 'primary')] : []));
    const focused = document.activeElement?.dataset?.row;
    const held = detail?.node.contains(document.activeElement) ? document.activeElement : null;
    const sections = [...groupBy(state.monitors)].map(([name, items]) => el('section', {}, el('h2', {}, name || t('Sans groupe')),
      el('div', { class: 'list' }, items.map((m) => {
        const open = detail && detail.id === m.id;
        const status = statusOf(m);
        const uptime = status.key === 'up' ? pct(m.uptime24h) : status.label;
        const row = el('button', { type: 'button', class: 'monitor', 'aria-expanded': String(!!open), 'data-row': m.id, onclick: () => openDetail(m.id) },
          el('span', { class: 'pill status-' + status.key, title: status.label + t(' · disponibilité sur 24 h') }, uptime),
          el('span', { class: 'monitor-name' }, el('strong', {}, m.name),
            el('small', {}, TYPES[m.type], m.system ? ' · ' + (state.systems.find((s) => s.id === m.system)?.name || '?') : null, certSoon(m) ? el('span', { class: 'cert-soon' }, t(' · certificat : {0} j', Math.max(certDays(m), 0))) : null)),
          beatsNode(m.beats),
          el('span', { class: 'latency' }, m.status === 'up' && m.fails === 0 ? m.lastMs + ' ms' : '—'));
        if (open) detail.update(m);
        return el('div', {}, row, open ? detail.node : null);
      }))));
    list.replaceChildren(...sections);
    if (focused) list.querySelector(`[data-row="${focused}"]`)?.focus({ preventScroll: true });
    held?.focus({ preventScroll: true });
    if (!state.monitors.length) list.append(el('p', { class: 'empty' }, t('Aucune sonde pour le moment.')));
  }

  return { update, close: every(60000, () => detail?.load()) };
}

const PERIODS = [['1h', t('1 heure')], ['12h', t('12 heures')], ['24h', t('24 heures')], ['7j', t('7 jours')], ['30j', t('30 jours')], ['90j', t('90 jours')]];

function chartCard(title, subtitle, filterable, onFilter) {
  const box = el('div', {});
  const filter = filterable ? el('input', { type: 'search', class: 'filter', placeholder: t('Filtrer…'), 'aria-label': t('Filtrer : ') + title, oninput: onFilter }) : null;
  const node = el('section', { class: 'panel chart-card' }, el('div', { class: 'card-head' }, el('div', {}, el('h3', {}, title), el('p', {}, subtitle)), filter), box);
  return { node, box, filter };
}

const findSystem = (id) => state.systems.find((s) => s.id === id) || state.systems[0];

function systemHeader(id, range, onRange) {
  const line = el('div', { class: 'facts' });
  const period = el('select', { class: 'period', 'aria-label': t('Période'), onchange: (e) => onRange(e.target.value) },
    PERIODS.map(([v, label]) => el('option', { value: v, selected: v === range }, label)));
  const machine = state.systems.length > 1 ? el('select', {
    class: 'period', 'aria-label': t('Système'),
    onchange: (e) => { sessionStorage.setItem('systeme', e.target.value); route(); },
  }, state.systems.map((s) => el('option', { value: s.id, selected: s.id === id }, s.name))) : null;
  const name = el('h1', {});
  return {
    node: el('section', { class: 'panel system-head' }, el('div', {}, name, line), el('div', { class: 'selects' }, machine, period)),
    update() {
      const system = findSystem(id), s = system.sample, info = system.info;
      name.textContent = system.name;
      line.replaceChildren(...[
        el('span', {}, el('span', { class: system.online ? 'dot-up' : 'dot-down', 'aria-hidden': 'true' }), system.online ? t('En ligne') : t('Hors ligne')),
        system.online && s ? el('span', { title: t('Allumé depuis') }, duration(s.uptime)) : null,
        info.os ? el('span', {}, info.os) : null,
        info.cpu ? el('span', { title: info.cores + t(' fils d’exécution') }, info.cpu) : null,
        s ? el('span', { title: t('Mémoire') }, gib(s.ramTotal)) : null,
      ].filter(Boolean));
    },
  };
}

function systemView() {
  const id = findSystem(Number(sessionStorage.getItem('systeme') || 0)).id;
  let range = sessionStorage.getItem('periode') || '1h', data = null;
  const head = systemHeader(id, range, (r) => { range = r; sessionStorage.setItem('periode', r); load(); });
  const draw = () => { if (data) drawSystem(data, cards); };
  const cards = {
    cpu: chartCard(t('Utilisation du CPU'), t('Utilisation moyenne du CPU à l’échelle du système')),
    ccpu: chartCard(t('Utilisation du CPU Docker'), t('Utilisation moyenne du CPU des conteneurs'), true, draw),
    mem: chartCard(t('Utilisation de la mémoire'), t('Mémoire utilisée et cache de fichiers')),
    cmem: chartCard(t('Utilisation de la mémoire Docker'), t('Utilisation de la mémoire des conteneurs'), true, draw),
    disk: chartCard(t('Utilisation du disque racine'), t('Espace occupé sur le disque système')),
    io: chartCard(t('E/S du disque racine'), t('Débit de lecture et d’écriture')),
    net: chartCard(t('Bande passante'), t('Trafic réseau des interfaces physiques')),
    cnet: chartCard(t('Entrée/Sortie réseau Docker'), t('Trafic réseau des conteneurs'), true, draw),
    load: chartCard(t('Charge moyenne'), t('Sur 1, 5 et 15 minutes')),
    temp: chartCard(t('Température'), t('Processeur')),
    swap: chartCard(t('Utilisation du swap'), t('Espace d’échange utilisé')),
    bat: chartCard(t('Batterie'), t('Charge de la batterie')),
  };
  if (!dockerSystems().some((s) => s.id === id)) {
    for (const key of ['ccpu', 'cmem', 'cnet']) delete cards[key];
  }
  const sample = findSystem(id).sample;
  if (sample?.temp === null) delete cards.temp;
  if (sample?.battery === null) delete cards.bat;
  main.replaceChildren(head.node, el('div', { class: 'charts' }, Object.values(cards).map((c) => c.node)));

  async function load() {
    try {
      data = await api('GET', `api/system/history?range=${range}&system=${id}`);
      draw();
    } catch (err) {
      cards.cpu.box.replaceChildren(el('p', { class: 'error' }, err.message));
    }
  }

  let frame = 0;
  const resize = () => {
    cancelAnimationFrame(frame);
    frame = requestAnimationFrame(draw);
  };
  const stop = every(30000, load);
  window.addEventListener('resize', resize);
  load();
  return {
    update: () => head.update(),
    close: () => {
      stop();
      cancelAnimationFrame(frame);
      window.removeEventListener('resize', resize);
    },
  };
}

function drawSystem(data, cards) {
  const { from, to, step, totals, host } = data;
  const containers = { ...data.containers, list: data.containers.list.filter((c) => !isUnit(c.name)) };
  const percent = (v, axis) => num(v, !axis && v >= 10 ? 0 : 1) + ' %';
  const size = (v, axis) => (v === 0 ? '0' : v >= 2 ** 30 ? num(v / 2 ** 30, 1) + t(' Gio') : num(v / 2 ** 20, axis || v >= 10 * 2 ** 20 ? 0 : 1) + t(' Mio'));
  const plain = (v) => num(v, v >= 10 ? 0 : 1);
  const degrees = (v) => num(v, 0) + ' °C';
  const one = (card, list, options) => cards[card] && areaChart(cards[card].box, {
    times: host.t, from, to, step, title: cards[card].node.querySelector('h3').textContent,
    series: list.map(([name, key, color]) => ({ name, color, values: host.v[key] })), ...options,
  });

  one('cpu', [['CPU', 'cpu', COLORS[0]]], { fmt: percent });
  one('mem', [[t('Utilisée'), 'mem', '#2fbf8b'], [t('Cache'), 'cache', '#1f6f55']], { fmt: size, max: totals.mem, stacked: true });
  one('disk', [[t('Occupé'), 'disk', COLORS[6]]], { fmt: size, max: totals.disk });
  one('io', [[t('Écriture'), 'dwrite', COLORS[1]], [t('Lecture'), 'dread', COLORS[0]]], { fmt: rate, unit: 1000 });
  one('net', [[t('Envoyé'), 'tx', COLORS[2]], [t('Reçu'), 'rx', COLORS[4]]], { fmt: rate, unit: 1000 });
  one('load', [['1 min', 'load1', COLORS[0]], ['5 min', 'load5', COLORS[1]], ['15 min', 'load15', COLORS[2]]], { fmt: plain });
  one('temp', [[t('Température'), 'temp', COLORS[1]]], { fmt: degrees });
  one('swap', [['Swap', 'swap', COLORS[4]]], { fmt: size, max: totals.swap || null, unit: 2 ** 20 });
  one('bat', [[t('Batterie'), 'bat', COLORS[5]]], { fmt: percent, max: 100 });

  const average = (values) => values.reduce((a, v) => a + (v || 0), 0) / (values.length || 1);
  const ranked = containers.list.slice().sort((a, b) => average(b.mem) - average(a.mem));
  const colors = new Map(ranked.slice(0, 7).map((c, i) => [c.name, COLORS[i]]));
  for (const [card, key, fmt, unit] of [['ccpu', 'cpu', percent, 1], ['cmem', 'mem', size, 2 ** 20], ['cnet', 'net', rate, 1000]]) {
    if (!cards[card]) continue;
    const wanted = cards[card].filter.value.trim().toLowerCase();
    let series;
    if (wanted) {
      series = ranked.filter((c) => (c.label || c.name).toLowerCase().includes(wanted))
        .map((c) => ({ name: c.label || c.name, color: colors.get(c.name) || COLORS[7], values: c[key] }));
    } else {
      series = ranked.slice(0, 7).map((c) => ({ name: c.label || c.name, color: colors.get(c.name), values: c[key] }));
      const rest = ranked.slice(7);
      if (rest.length) {
        series.push({
          name: t('Autres ({0})', rest.length), color: OTHER,
          values: containers.t.map((_, i) => (rest.every((c) => c[key][i] === null) ? null : rest.reduce((a, c) => a + (c[key][i] || 0), 0))),
        });
      }
    }
    areaChart(cards[card].box, {
      times: containers.t, series, from, to, step, fmt, unit, stacked: true, legend: true,
      title: cards[card].node.querySelector('h3').textContent,
    });
  }
}

function journalView() {
  const box = el('div', { class: 'panel' });
  main.replaceChildren(el('h1', {}, t('Journal des alertes')), box);
  const load = async () => {
    try {
      box.replaceChildren(eventTable(await api('GET', 'api/events'), true));
    } catch (err) {
      box.replaceChildren(el('p', { class: 'error' }, err.message));
    }
  };
  load();
  return { update() {}, close: every(30000, load) };
}

function applyUI() {
  const { title, background } = state.ui;
  document.title = title;
  $('#brand').textContent = title;
  const root = document.documentElement.style;
  if (background) root.setProperty('--background', `url("${new URL('api/background?v=' + background, location.href).href}")`);
  else root.removeProperty('--background');
}

function settingsPanel(title) {
  const message = el('p', { role: 'status', class: 'muted message' });
  const run = async (action, done = t('Enregistré.')) => {
    message.textContent = '…';
    try {
      await action();
      await refresh(true);
      message.textContent = done;
    } catch (err) {
      message.textContent = err.message;
    }
  };
  const node = el('section', { class: 'panel' }, el('h3', {}, title));
  return { node, run, message, add: (...children) => node.append(...children.filter(Boolean), message) };
}

function toggle(label, checked, onChange) {
  const box = check('', label, checked);
  box.firstChild.addEventListener('change', (e) => onChange(e.target.checked));
  return box;
}

const save = (values) => api('PUT', 'api/settings', values);

function appearancePanel(ui, rerender) {
  const panel = settingsPanel(t('Apparence'));
  const title = input('title', ui.title, { maxlength: 40 });
  const host = input('host', ui.host, { maxlength: 40 });
  const file = el('input', {
    type: 'file', accept: 'image/png,image/jpeg,image/webp,image/gif,image/svg+xml',
    onchange: () => {
      const [picture] = file.files;
      file.value = '';
      if (picture) panel.run(() => chain(api('POST', 'api/settings/background', picture), rerender), t('Fond changé.'));
    },
  });
  panel.add(
    el('div', { class: 'row' }, field(t('Titre'), title), field(t('Nom de la machine'), host)),
    el('div', { class: 'toolbar' }, button(t('Enregistrer les noms'), () => panel.run(() => save({ title: title.value, host: host.value })), 'primary')),
    field(t('Langue de cette installation'), el('select', {
      onchange: (e) => panel.run(async () => {
        await save({ language: e.target.value });
        setLanguage(e.target.value);
      }),
    }, el('option', { value: 'fr', selected: ui.language === 'fr' }, 'Français'), el('option', { value: 'en', selected: ui.language === 'en' }, 'English')),
    t('Utilisée pour les alertes, les messages des sondes et par défaut à l’écran.')),
    field(t('Fond d’écran'), file, t('PNG, JPEG, WebP, GIF ou SVG, 8 Mo au maximum.')),
    ui.background ? el('div', { class: 'toolbar' }, button(t('Revenir au fond d’origine'),
      () => panel.run(() => chain(api('DELETE', 'api/settings/background'), rerender), t('Fond d’origine rétabli.')))) : null);
  return panel.node;
}

const choices = (...items) => el('div', { class: 'choices' }, items);

function homePanel(ui) {
  const panel = settingsPanel(t('Accueil'));
  let hiddenGroups = ui.hiddenGroups.slice();
  const groups = state.categories;
  panel.add(
    choices(
      toggle(t('Titre et heure'), ui.hero, (on) => panel.run(() => save({ hero: on }))),
      toggle(t('Tableau des systèmes'), ui.system, (on) => panel.run(() => save({ system: on })))),
    groups.length ? el('h4', {}, t('Catégories affichées')) : null,
    el('div', { class: 'choices' }, groups.map((g) => toggle(g || t('Services'), !hiddenGroups.includes(g), (on) => {
      hiddenGroups = hiddenGroups.filter((x) => x !== g);
      if (!on) hiddenGroups.push(g);
      panel.run(() => save({ hiddenGroups }));
    }))));
  return panel.node;
}

function containersPanel(settings, rerender) {
  const panel = settingsPanel(t('Conteneurs et services'));
  panel.add(
    settings.docker ? null : el('p', { class: 'muted' }, t('Vigie n’a pas accès à Docker. C’est facultatif : le fichier README explique comment l’activer.')),
    settings.machines.some((m) => m.items.length) ? el('p', { class: 'muted' }, t('Ce qui est décoché disparaît des graphiques et du tableau de consommation.')) : null,
    choices([
      toggle(t('Afficher les conteneurs Docker'), settings.showDocker, (on) => panel.run(() => save({ showDocker: on }))),
      toggle(t('Afficher les services'), settings.showServices, (on) => panel.run(() => save({ showServices: on }))),
      toggle(t('Afficher aussi les services système'), settings.systemServices, (on) => panel.run(() => chain(save({ systemServices: on }), rerender))),
    ]),
    ...settings.machines.filter((m) => m.items.length).flatMap((m) => [
      el('h4', {}, m.name),
      choices(m.items.map((c) => {
        const tile = toggle(shownName(c), !c.hidden, (on) => panel.run(() => save({ hide: { system: m.id, names: [c.name], hidden: !on } })));
        if (isUnit(c.name)) tile.append(el('small', {}, t('service')));
        else if (m.live && !c.running) tile.append(el('small', {}, t('arrêté')));
        return tile;
      })),
    ]));
  return panel.node;
}

const CHANNELS = {
  discord: { label: 'Discord', fields: [['url', t('Adresse du webhook'), 'password', 'https://discord.com/api/webhooks/…']] },
  telegram: {
    label: 'Telegram',
    help: t('Crée un bot avec @BotFather, envoie-lui un message, puis relève l’identifiant de la discussion.'),
    fields: [['token', t('Jeton du bot'), 'password'], ['chat', t('Identifiant de la discussion'), 'text', t('123456789 ou @canal')]],
  },
  email: {
    label: 'E-mail',
    fields: [['host', t('Serveur SMTP'), 'text', 'smtp.exemple.com'], ['port', t('Port'), 'number', '587'], ['security', t('Chiffrement'), 'select'],
      ['username', t('Nom d’utilisateur (facultatif)'), 'text'], ['password', t('Mot de passe'), 'password'],
      ['from', t('Expéditeur'), 'text', 'vigie@exemple.com'], ['to', t('Destinataires'), 'text', t('séparés par des virgules')]],
  },
  ntfy: {
    label: 'ntfy',
    fields: [['server', t('Serveur'), 'url', 'https://ntfy.sh'], ['topic', t('Sujet'), 'text'], ['token', t('Jeton (facultatif)'), 'password']],
  },
  webhook: {
    label: 'Webhook',
    help: t('Reçoit en POST un JSON : status, name, message, target, duration, time.'),
    fields: [['url', t('Adresse'), 'url', 'https://…']],
  },
};

function channelForm(rerender) {
  const box = el('div', {});
  let inputs = {};
  const show = (type) => {
    inputs = {};
    box.replaceChildren(CHANNELS[type].help ? el('p', { class: 'muted' }, CHANNELS[type].help) : '',
      ...CHANNELS[type].fields.map(([key, label, kind, placeholder]) => {
        inputs[key] = kind === 'select'
          ? el('select', {}, [['starttls', 'STARTTLS (port 587)'], ['tls', 'TLS (port 465)'], ['none', t('Aucun')]].map(([v, t]) => el('option', { value: v }, t)))
          : input(key, key === 'port' ? '587' : '', { type: kind, placeholder, autocomplete: kind === 'password' ? 'new-password' : 'off' });
        return field(label, inputs[key]);
      }));
  };
  const name = input('name', '', { required: true, maxlength: 40 });
  const type = el('select', { name: 'type', onchange: (e) => show(e.target.value) },
    Object.entries(CHANNELS).map(([k, c]) => el('option', { value: k }, c.label)));
  show('discord');
  form(t('Ajouter un moyen d’alerte'), [field(t('Nom'), name), field(t('Type'), type), box], t('Ajouter'), async () => {
    const config = Object.fromEntries(Object.entries(inputs).map(([k, node]) => [k, node.value]));
    await api('POST', 'api/channels', { name: name.value, type: type.value, config });
    await rerender();
  });
}

const item = (title, detail, ...actions) => el('div', { class: 'item' },
  el('div', { class: 'item-name' }, el('strong', {}, title), el('small', {}, detail)), el('div', { class: 'item-actions' }, actions));

const RULES = [
  { key: 'battery', title: t('Coupure de courant'), detail: t('Une machine portable passe sur batterie') },
  { key: 'disk', title: t('Disque presque plein'), detail: t('Au-delà du seuil pendant 2 minutes'), number: 'diskPct', unit: '%', min: 50, max: 99 },
  { key: 'temp', title: t('Température élevée'), detail: t('Au-delà du seuil pendant 2 minutes'), number: 'tempC', unit: '°C', min: 40, max: 110 },
  { key: 'offline', title: t('Machine injoignable'), detail: t('Un agent ne donne plus de nouvelles'), number: 'offlineMin', unit: 'min', min: 1, max: 60 },
  { key: 'game', title: t('Serveur de jeu arrêté'), detail: t('Un serveur Pterodactyl qui tournait reste arrêté une minute') },
  { key: 'update', title: t('Mise à jour disponible'), detail: t('Une nouvelle version de Vigie est publiée') },
  { key: 'cert', title: t('Certificat HTTPS bientôt expiré'), detail: t('Pour les sondes HTTPS'), number: 'certDays', unit: t('jours avant'), min: 1, max: 60 },
];

function ruleRow(panel, rules, r) {
  const threshold = r.number ? el('input', {
    type: 'number', class: 'threshold', min: r.min, max: r.max, value: rules[r.number], 'aria-label': r.title + t(' : seuil'),
    onchange: (e) => panel.run(() => save({ rules: { [r.number]: Number(e.target.value) } })),
  }) : null;
  return item(r.title, r.detail,
    threshold, r.number ? el('span', { class: 'muted' }, r.unit) : null,
    toggle(t('Actif'), rules[r.key], (on) => panel.run(() => save({ rules: { [r.key]: on } }))));
}

function routesPanel(settings, rerender) {
  const panel = settingsPanel(t('Qui reçoit quoi'));
  const { channels, routes } = settings;
  if (channels.length < 2) {
    panel.add(el('p', { class: 'muted' }, t('Ajoute au moins deux moyens d’alerte pour choisir qui reçoit quoi.')));
    return panel.node;
  }
  const fallback = channels.filter((c) => c.default).map((c) => c.name).join(', ') || t('personne');
  const row = (source, name, detail) => {
    const chosen = routes[source] || [];
    return item(name, chosen.length ? detail : [detail, t('par défaut : {0}', fallback)].filter(Boolean).join(' · '),
      channels.map((c) => el('button', {
        type: 'button', class: 'btn chip', 'aria-pressed': String(chosen.includes(c.id)),
        onclick: () => panel.run(() => {
          const next = chosen.includes(c.id) ? chosen.filter((id) => id !== c.id) : [...chosen, c.id];
          return chain(api('PUT', 'api/routes', { source, channels: next }), rerender);
        }),
      }, c.name)));
  };
  const group = (title, rows) => (rows.length ? [el('h4', {}, title), ...rows] : []);
  panel.add(
    el('p', { class: 'muted' }, t('Sans choix, l’alerte part vers les moyens « par défaut ». Un choix ici remplace le défaut pour cette ligne.')),
    ...group(t('Sondes'), state.monitors.map((m) => row('mon:' + m.id, m.name, TYPES[m.type]))),
    ...group(t('Machines'), state.systems.map((s) => row('sys:' + s.id, s.name, ''))),
    ...group(t('Serveurs de jeu'), settings.pterodactyl.panels.flatMap((p) => [
      row('panel:' + p.id, t('Tous les serveurs de « {0} »', p.name), ''),
      ...p.servers.map((g) => row(`game:${p.id}:${g.id}`, g.name, p.name)),
    ])));
  return panel.node;
}

function discordInline(line) {
  const readable = line.replace(/<@&\d+>/g, '@' + t('rôle')).replace(/<@\d+>/g, '@' + t('membre'));
  const out = [];
  let bold = false;
  for (const part of readable.split(/(\\.|\*\*)/)) {
    if (part === '**') bold = !bold;
    else if (part) {
      const value = part.length === 2 && part[0] === '\\' ? part[1] : part;
      out.push(bold ? el('strong', {}, value) : value);
    }
  }
  return out;
}

function discordPreview(message) {
  const lines = (content) => content.split('\n').map((line) => {
    for (const [prefix, kind] of [['### ', 'd-sub'], ['# ', 'd-title'], ['-# ', 'd-small'], ['> ', 'd-quote']]) {
      if (line.startsWith(prefix)) return el('div', { class: kind }, discordInline(line.slice(prefix.length)));
    }
    return el('div', {}, line ? discordInline(line) : ' ');
  });
  const block = (c) => {
    if (c.type === 10) return el('div', {}, lines(c.content));
    if (c.type === 14) return el('hr', {});
    if (c.type === 12) return el('img', { class: 'd-image', src: c.items[0].media.url, alt: '' });
    const box = el('div', { class: 'd-embed' }, c.components.map(block));
    if (c.accent_color !== undefined) box.style.borderLeft = '4px solid #' + c.accent_color.toString(16).padStart(6, '0');
    return box;
  };
  return [
    el('div', { class: 'd-who' }, el('img', { src: message.avatar_url || 'icon.svg', alt: '' }), el('strong', {}, message.username), el('span', { class: 'd-app' }, 'APP')),
    ...message.components.map(block),
  ];
}

const STYLE_COLORS = { down: '#e5484d', up: '#2fbf5b' };
const STYLE_LINES = [['hideReason', t('Raison')], ['hideType', t('Type')], ['hideAddress', t('Adresse')], ['hideDuration', t('Durée de la panne')], ['hideFooter', t('Pied de message')]];

function stylePane(status, saved) {
  const title = input('title', saved.title, { maxlength: 200, placeholder: '{name}' });
  const subtitle = input('subtitle', saved.subtitle, { maxlength: 200, placeholder: '{state}' });
  const extra = el('textarea', { rows: 2, maxlength: 1000 });
  extra.value = saved.extra || '';
  const footer = input('footer', saved.footer, { maxlength: 200, placeholder: '{host} · {date}' });
  const colored = check('colored', t('Barre de couleur'), !!saved.color);
  const color = el('input', { type: 'color', value: saved.color || STYLE_COLORS[status], 'aria-label': t('Couleur'),
    oninput: () => { colored.firstChild.checked = true; } });
  const mention = el('select', {}, [['', t('Personne')], ['here', '@here'], ['everyone', '@everyone'], ['role', t('Un rôle')], ['user', t('Un membre')]]
    .map(([value, label]) => el('option', { value, selected: value === (saved.mention || '') }, label)));
  const mentionId = input('mentionId', saved.mentionId, { inputmode: 'numeric', maxlength: 25 });
  const idField = field(t('Identifiant Discord'), mentionId, t('Dans Discord : active le mode développeur, puis clic droit et « Copier l’identifiant ».'));
  const image = input('image', saved.image, { type: 'url', maxlength: 500, placeholder: 'https://…' });
  const lines = STYLE_LINES.filter(([key]) => status === 'up' || key !== 'hideDuration')
    .map(([key, label]) => [key, check(key, label, !saved[key])]);
  const sync = () => { idField.hidden = mention.value !== 'role' && mention.value !== 'user'; };
  mention.addEventListener('change', sync);
  sync();
  const node = el('div', {},
    field(t('Titre'), title), field(t('Sous-titre'), subtitle), field(t('Texte en plus'), extra),
    choices(lines.map(([, box]) => box)), field(t('Pied de message'), footer),
    el('div', { class: 'color-row' }, colored, color),
    field(t('Qui mentionner'), mention), idField, field(t('Image (adresse https)'), image));
  return {
    node,
    read: () => ({
      title: title.value, subtitle: subtitle.value, extra: extra.value, footer: footer.value, image: image.value,
      color: colored.firstChild.checked ? color.value : '', mention: mention.value, mentionId: mentionId.value,
      ...Object.fromEntries(lines.map(([key, box]) => [key, !box.firstChild.checked])),
    }),
    reset: () => {
      for (const control of [title, subtitle, extra, footer, image, mention, mentionId]) control.value = '';
      colored.firstChild.checked = false;
      color.value = STYLE_COLORS[status];
      for (const [, box] of lines) box.firstChild.checked = true;
      sync();
    },
  };
}

function styleForm(channel, rerender) {
  const saved = channel.style || {};
  const panes = { down: stylePane('down', saved.down || {}), up: stylePane('up', saved.up || {}) };
  const sender = input('sender', saved.sender, { maxlength: 80, placeholder: t('Statut {0}', '{host}') });
  const avatar = input('avatar', saved.avatar, { type: 'url', maxlength: 500, placeholder: 'https://…' });
  const preview = el('div', { class: 'd-preview', 'aria-live': 'polite' });
  const message = el('p', { role: 'status', class: 'muted message' });
  let current = 'down', timer = null, serial = 0;
  const read = () => ({ sender: sender.value, avatar: avatar.value, down: panes.down.read(), up: panes.up.read() });
  const show = async () => {
    const mine = ++serial;
    try {
      const drawn = await api('POST', 'api/preview', { status: current, style: read() });
      if (mine === serial) preview.replaceChildren(...discordPreview(drawn));
    } catch (err) {
      if (mine === serial) preview.replaceChildren(el('p', { class: 'error' }, err.message));
    }
  };
  const later = () => {
    clearTimeout(timer);
    timer = setTimeout(show, 300);
  };
  const tabs = segmented([['down', t('Panne')], ['up', t('Retour en ligne')]], current, (value) => {
    current = value;
    panes.down.node.hidden = value !== 'down';
    panes.up.node.hidden = value !== 'up';
    show();
  });
  tabs.setAttribute('aria-label', t('Message'));
  panes.up.node.hidden = true;
  const test = button(t('Envoyer un essai'), async () => {
    test.disabled = true;
    message.textContent = '…';
    try {
      await api('POST', `api/channels/${channel.id}/test`, { status: current, style: read() });
      message.textContent = t('Message de test envoyé.');
    } catch (err) {
      message.textContent = err.message;
    }
    test.disabled = false;
  });
  const fields = el('div', { oninput: later, onchange: later },
    tabs, preview, panes.down.node, panes.up.node,
    el('h4', {}, t('Pour les deux messages')),
    field(t('Nom affiché'), sender), field(t('Photo (adresse https)'), avatar),
    el('p', { class: 'muted' }, t('Variables : {0}', '{name} {state} {reason} {type} {address} {duration} {host} {date}')),
    el('div', { class: 'toolbar' }, test, button(t('Revenir au message par défaut'), () => {
      panes[current].reset();
      show();
    })),
    message);
  form(t('Message de « {0} »', channel.name), [fields], t('Enregistrer'), async () => {
    await api('PUT', 'api/channels/' + channel.id, { style: read() });
    await rerender();
  });
  show();
}

function alertsPanel(settings, rerender) {
  const panel = settingsPanel(t('Alertes'));
  panel.add(
    toggle(t('Envoyer les alertes'), settings.alertsEnabled, (on) => panel.run(() => save({ alertsEnabled: on }))),
    el('div', { class: 'toolbar' }, el('span', { class: 'muted grow' },
      settings.mutedUntil ? t('Alertes en pause jusqu’à {0}', dateTime(settings.mutedUntil)) : t('Pause pendant une maintenance')),
    ...[[60, t('1 h')], [480, t('8 h')], [1440, t('24 h')]].map(([minutes, label]) => button(label, () => panel.run(() => chain(save({ muteMinutes: minutes }), rerender)))),
    settings.mutedUntil ? button(t('Reprendre'), () => panel.run(() => chain(save({ muteMinutes: 0 }), rerender)), 'primary') : null),
    ...settings.channels.map((c) => item(c.name, [CHANNELS[c.type]?.label || c.type, c.hint].filter(Boolean).join(' · '),
      toggle(t('Actif'), c.enabled, (on) => panel.run(() => api('PUT', 'api/channels/' + c.id, { enabled: on }))),
      toggle(t('Par défaut'), c.default, (on) => panel.run(() => chain(api('PUT', 'api/channels/' + c.id, { default: on }), rerender))),
      c.type === 'discord' ? button(t('Personnaliser'), () => styleForm(c, rerender)) : null,
      button(t('Tester'), () => panel.run(() => api('POST', `api/channels/${c.id}/test`, {}), t('Message de test envoyé.'))),
      button(t('Supprimer'), () => confirmDelete(t('« {0} »', c.name), () => chain(api('DELETE', 'api/channels/' + c.id), rerender),
        t('Vigie n’enverra plus rien par ce moyen.')), 'danger'))),
    settings.channels.length ? null : el('p', { class: 'muted' }, t('Aucun moyen d’alerte : ajoute Discord, Telegram, un e-mail, ntfy ou un webhook.')),
    el('div', { class: 'toolbar' }, button(t('Ajouter un moyen d’alerte'), () => channelForm(rerender), 'primary')),
    el('h4', {}, t('Quand me prévenir')),
    ...RULES.map((r) => ruleRow(panel, settings.rules, r)),
    el('p', { class: 'muted' }, t('Les sondes se règlent une par une, avec « Envoyer des alertes ».')));
  return panel.node;
}

function agentDialog(name, token, address) {
  openDialog(t('Agent de « {0} »', name),
    el('p', {}, t('Sur la machine à surveiller, copie le dossier de Vigie puis lance :')),
    el('pre', {}, 'sh install.sh'),
    el('p', {}, t('Choisis « Un agent », puis « {0} ». Il te demandera :', address ? t('Vigie vient les chercher') : t('Cette machine les envoie à Vigie'))),
    el('p', {}, address ? t('L’adresse de cette machine sur ton VPN') : t('L’adresse de Vigie')),
    el('pre', {}, address ? new URL(address).hostname : location.origin),
    el('p', {}, t('Le jeton')),
    el('pre', {}, token),
    el('p', { class: 'muted' }, address
      ? t('Le jeton ne sera plus affiché. Donne l’adresse de ton VPN, jamais une adresse publique.')
      : t('Le jeton ne sera plus affiché. Change l’adresse si cette machine joint Vigie autrement, par un VPN par exemple.')));
}

function systemForm(rerender) {
  const name = input('name', '', { required: true, maxlength: 40 });
  const address = input('address', '', { type: 'url', placeholder: 'http://100.x.y.z:8096' });
  const where = field(t('Adresse de l’agent'), address, t('Son adresse sur ton VPN ou ton réseau.'));
  const mode = el('select', { name: 'mode', onchange: () => sync() },
    el('option', { value: 'push' }, t('La machine les envoie à Vigie')),
    el('option', { value: 'pull' }, t('Vigie va les chercher (la machine ne peut pas joindre Vigie)')));
  const sync = () => {
    where.hidden = mode.value !== 'pull';
    address.required = mode.value === 'pull';
  };
  sync();
  let created = null;
  form(t('Ajouter un système'), [field(t('Nom de la machine'), name), field(t('Comment arrivent ses mesures ?'), mode), where], t('Ajouter'), async () => {
    const target = mode.value === 'pull' ? address.value : '';
    const { token } = await api('POST', 'api/systems', { name: name.value, address: target });
    created = { name: name.value, token, address: target };
  });
  dialog.addEventListener('close', async () => {
    if (!created) return;
    await refresh(true);
    await rerender();
    agentDialog(created.name, created.token, created.address);
  }, { once: true });
}

function systemsPanel(rerender) {
  const panel = settingsPanel(t('Systèmes'));
  const rename = (s) => {
    const value = input('name', s.name, { required: true, maxlength: 40 });
    form(t('Renommer le système'), [field(t('Nom'), value)], t('Enregistrer'), async () => {
      await api('PUT', 'api/systems/' + s.id, { name: value.value });
      await rerender();
    });
  };
  panel.add(
    ...state.systems.filter((s) => s.id !== 0).map((s) => item(s.name,
      [s.online ? t('En ligne') : s.lastSeen ? t('Hors ligne') : t('En attente de son agent'), s.pull ? t('interrogé par Vigie') : t('envoie ses mesures')].join(' · '),
      toggle(t('Conteneurs'), s.follow, (on) => panel.run(() => chain(api('PUT', 'api/systems/' + s.id, { docker: on }), rerender))),
      button(t('Renommer'), () => rename(s)),
      button(t('Supprimer'), () => confirmDelete(t('le système « {0} »', s.name), async () => { await api('DELETE', 'api/systems/' + s.id); await refresh(true); await rerender(); }), 'danger'))),
    el('p', { class: 'muted' }, t('Ajoute d’autres machines à l’accueil : un petit agent donne leurs mesures à Vigie. L’installation de l’agent propose aussi de suivre leurs conteneurs.')),
    el('div', { class: 'toolbar' }, button(t('Ajouter un système'), () => systemForm(rerender), 'primary')));
  return panel.node;
}

function panelForm(current, rerender) {
  const name = input('name', current ? current.name : '', { maxlength: 40, placeholder: 'Pterodactyl' });
  const address = input('url', current ? current.url : '', { type: 'url', required: true, placeholder: 'https://panel.exemple.com' });
  const key = input('key', '', {
    type: 'password', autocomplete: 'new-password', required: !current,
    placeholder: current ? t('Laisser vide pour garder la clé actuelle') : 'ptlc_…',
  });
  form(current ? t('Modifier le panel') : t('Ajouter un panel'), [
    el('p', { class: 'muted' }, t('Crée une clé dans ton panel : Account → API Credentials. Elle n’est jamais réaffichée.')),
    el('p', { class: 'muted' }, t('Une clé client a les mêmes droits que ton compte (console, fichiers, arrêt). Vigie ne fait que lire ; restreins la clé à l’adresse de cette machine avec « Allowed IPs ».')),
    field(t('Nom'), name), field(t('Adresse du panel'), address), field(t('Clé API client'), key),
  ], current ? t('Enregistrer') : t('Connecter'), async () => {
    const values = { name: name.value, url: address.value, key: key.value };
    await api(current ? 'PUT' : 'POST', current ? 'api/panels/' + current.id : 'api/panels', values);
    await rerender();
  });
}

function pterodactylPanel({ home, panels }, rerender) {
  const panel = settingsPanel('Pterodactyl');
  const change = (p, values) => panel.run(() => chain(api('PUT', 'api/panels/' + p.id, values), rerender));
  panel.add(
    el('p', { class: 'muted' }, t('Affiche tes serveurs de jeu sur l’accueil et prévient quand l’un d’eux s’arrête.')),
    ...panels.map((p) => item(p.name, [p.url, p.error || t('Serveurs trouvés : {0}', p.servers.length)].join(' · '),
      toggle(t('Tous les serveurs (admin)'), p.all, (on) => change(p, { all: on })),
      button(t('Modifier'), () => panelForm(p, rerender)),
      button(t('Supprimer'), () => confirmDelete(t('le panel « {0} »', p.name), () => chain(api('DELETE', 'api/panels/' + p.id), rerender),
        t('La clé est effacée de Vigie. Rien ne change dans ton panel.')), 'danger'))),
    panels.length ? choices(toggle(t('Afficher sur l’accueil'), home, (on) => panel.run(() => save({ gamesHome: on })))) : null,
    el('div', { class: 'toolbar' }, button(t('Ajouter un panel'), () => panelForm(null, rerender), 'primary')));
  return panel.node;
}

const installUpdate = () => chain(api('POST', 'api/update', {}), () => refresh(true));

function updatesPanel(update, rerender) {
  const panel = settingsPanel(t('Mises à jour'));
  const checked = update.checked ? t('Dernière recherche : {0}', dateTime(update.checked)) : t('Aucune recherche pour le moment.');
  panel.add(
    el('p', {}, t('Version installée : {0}', update.current)),
    el('p', { class: 'muted' }, update.latest ? t('Dernière version publiée : {0}', update.latest) + ' · ' + checked : checked),
    choices([
      toggle(t('Chercher les mises à jour'), update.check, (on) => panel.run(() => chain(save({ updateCheck: on }), rerender))),
      update.updater || update.auto
        ? toggle(t('Installer automatiquement'), update.auto, (on) => panel.run(() => chain(save({ updateAuto: on }), rerender)))
        : null,
    ].filter(Boolean)),
    update.updater || update.auto
      ? el('p', { class: 'muted' }, t('Avec l’installation automatique, Vigie installe sans rien demander tout ce qui est publié sur son dépôt, puis redémarre.'))
      : null,
    el('div', { class: 'toolbar' },
      button(t('Vérifier maintenant'), () => panel.run(() => chain(api('POST', 'api/update/check', {}), rerender))),
      update.available && update.updater && update.state !== 'running'
        ? button(t('Mettre à jour vers {0}', update.latest), () => panel.run(() => chain(installUpdate(), rerender), t('Mise à jour lancée.')), 'primary')
        : null),
    update.available && !update.updater ? el('p', {}, t('Pour mettre à jour, dans le dossier de Vigie sur ton serveur :')) : null,
    update.available && !update.updater ? el('pre', {}, 'git pull\nsh install.sh') : null,
    update.updater ? null : el('p', { class: 'muted' }, t('Pour mettre à jour d’un clic depuis ici, relance sh install.sh et active le bouton de mise à jour.')),
    update.state === 'failed' ? el('p', { class: 'error' }, t('La dernière mise à jour a échoué.')) : null,
    update.log ? el('details', {}, el('summary', {}, t('Voir le détail')), el('pre', {}, update.log)) : null,
    el('p', { class: 'muted' }, t('La recherche interroge GitHub deux fois par jour. Les agents des autres machines se mettent à jour séparément.')));
  return panel.node;
}

let shownMute = 0;

function showMuted(until) {
  const box = $('#muted');
  box.hidden = !until;
  if (until === shownMute) return;
  shownMute = until;
  if (until) {
    box.replaceChildren(el('span', {}, t('Alertes en pause jusqu’à {0}', dateTime(until))),
      button(t('Reprendre'), () => chain(save({ muteMinutes: 0 }), () => refresh(true)), 'primary'));
  }
}

let runningVersion = null, shownUpdate = '';

function showUpdate(update) {
  const box = $('#update');
  if (update) {
    if (runningVersion && runningVersion !== update.current) location.reload();
    runningVersion = update.current;
  }
  box.hidden = !update || (!update.available && update.state !== 'running');
  if (box.hidden) return;
  const signature = JSON.stringify([update.state, update.latest, update.updater, update.page]);
  if (signature === shownUpdate) return;
  shownUpdate = signature;
  if (update.state === 'running') {
    box.replaceChildren(el('span', {}, t('Mise à jour en cours, Vigie va redémarrer…')));
    return;
  }
  box.replaceChildren(
    el('span', {}, update.state === 'failed' ? t('La mise à jour vers {0} a échoué.', update.latest) : t('Vigie {0} est disponible.', update.latest)),
    el('a', { href: update.page + '/tag/v' + update.latest, target: '_blank', rel: 'noopener' }, t('Voir les nouveautés')),
    update.updater
      ? button(t('Mettre à jour'), async ({ currentTarget: control }) => {
        control.disabled = true;
        try {
          await installUpdate();
        } catch (err) {
          control.textContent = err.message;
        }
      }, 'primary')
      : el('a', { href: '#/reglages' }, t('Comment faire')));
}

function accountPanel(settings) {
  const panel = settingsPanel(t('Compte'));
  const secret = (name, autocomplete) => input(name, '', { type: 'password', autocomplete, required: true, minlength: autocomplete === 'new-password' ? 8 : null, maxlength: 72 });
  const current = secret('current', 'current-password'), next = secret('password', 'new-password'), again = secret('again', 'new-password');
  panel.add(
    el('p', {}, t('Connecté en tant que '), el('strong', {}, state.user), '.'),
    choices([toggle(t('Demander une connexion pour voir'), settings.private, (on) => panel.run(() => save({ private: on })))]),
    el('form', {
      onsubmit: (e) => {
        e.preventDefault();
        if (next.value !== again.value) {
          panel.message.textContent = t('Les deux nouveaux mots de passe sont différents.');
          return;
        }
        panel.run(async () => {
          await api('POST', 'api/password', { current: current.value, password: next.value });
          e.target.reset();
        }, t('Mot de passe changé. Les autres appareils sont déconnectés.'));
      },
    }, field(t('Mot de passe actuel'), current),
      el('div', { class: 'row' }, field(t('Nouveau mot de passe'), next), field(t('Encore une fois'), again)),
      el('div', { class: 'toolbar' }, el('button', { type: 'submit', class: 'btn primary' }, t('Changer le mot de passe')), button(t('Se déconnecter'), logout))),
    el('p', { class: 'muted' }, t('Mot de passe oublié ? Depuis le serveur : docker exec -it vigie /vigie passwd')));
  return panel.node;
}

function settingsView() {
  let shown = null;
  const box = el('div', {});
  main.replaceChildren(el('h1', {}, t('Réglages')), box);

  async function render() {
    if (!state.user) {
      box.replaceChildren(el('section', { class: 'panel' }, el('p', {}, t('Connecte-toi pour changer les réglages.')),
        button(accountLabel(), loginDialog, 'primary')));
      return;
    }
    const settings = await api('GET', 'api/settings');
    const top = window.scrollY;
    box.replaceChildren(
      appearancePanel(settings.ui, render),
      homePanel(settings.ui),
      systemsPanel(render),
      alertsPanel(settings, render),
      routesPanel(settings, render),
      containersPanel(settings, render),
      pterodactylPanel(settings.pterodactyl, render),
      updatesPanel(settings.update, render),
      accountPanel(settings));
    window.scrollTo(0, top);
  }

  return {
    update() {
      if (shown !== state.user) {
        shown = state.user;
        render().catch((err) => box.replaceChildren(el('p', { class: 'error' }, err.message)));
      }
    },
  };
}

const ROUTES = { '#/': homeView, '#/surveillance': monitorsView, '#/systeme': systemView, '#/journal': journalView, '#/reglages': settingsView };

function lockScreen() {
  return el('section', { class: 'panel lock' }, el('h1', {}, state.ui.title),
    el('p', {}, t('Connecte-toi pour voir ce tableau de bord.')),
    button(accountLabel(), loginDialog, 'primary'));
}

function route() {
  if (!state || state.locked) return;
  const hash = ROUTES[location.hash] ? location.hash : '#/';
  view?.close?.();
  hideTooltip();
  for (const a of $('#nav').children) a.classList.toggle('active', a.getAttribute('href') === hash);
  view = ROUTES[hash]();
  view.update();
}

let asked = 0, applied = 0;

async function refresh(force) {
  if (!force && document.hidden) return;
  const mine = ++asked;
  try {
    const next = await api('GET', 'api/state');
    if (mine < applied) return;
    applied = mine;
    const previous = state;
    state = next;
    $('#offline').hidden = true;
    $('#account').textContent = state.user || accountLabel();
    applyUI();
    showUpdate(state.update);
    showMuted(state.mutedUntil);
    $('#nav').hidden = $('#mode').hidden = !!state.locked;
    if (state.locked) {
      if (previous && previous.locked) return;
      view?.close?.();
      view = null;
      hideTooltip();
      main.replaceChildren(lockScreen());
      if (!previous && !state.hasUser) setupDialog();
    } else if (!previous || previous.locked) {
      route();
      if (!previous && !state.hasUser) setupDialog();
    } else view?.update();
  } catch {
    $('#offline').hidden = false;
  }
}

function showMode() {
  $('#mode').textContent = useLan ? t('Réseau local') : 'Tailscale';
}
$('#mode').addEventListener('click', () => {
  useLan = !useLan;
  sessionStorage.setItem('adresses', useLan ? 'lan' : 'ts');
  showMode();
  view?.update();
});
showMode();
document.documentElement.lang = LANG;
for (const node of document.querySelectorAll('[data-t]')) node.textContent = t(node.textContent);
$('#mode').title = t($('#mode').title);
$('#lang').textContent = LANG === 'en' ? 'FR' : 'EN';
$('#lang').title = LANG === 'en' ? 'Afficher en français' : 'Show in English';
$('#lang').addEventListener('click', () => setLanguage(LANG === 'en' ? 'fr' : 'en'));
window.addEventListener('keydown', (e) => {
  if (e.key !== '/' || e.ctrlKey || e.metaKey || dialog.open || /^(INPUT|TEXTAREA|SELECT)$/.test(document.activeElement?.tagName)) return;
  const search = [...main.querySelectorAll('input.search')].find((x) => x.offsetParent);
  if (!search) return;
  e.preventDefault();
  search.focus();
});
window.addEventListener('hashchange', route);
document.addEventListener('visibilitychange', () => refresh(false));
setInterval(() => refresh(false), 10000);
refresh(true);
