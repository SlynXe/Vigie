'use strict';

const COLORS = ['#338ced', '#e76624', '#00a888', '#d28e05', '#e24d8b', '#0aac23', '#9887ef', '#eb6263'];
const OTHER = '#8a8f98';

function niceMax(peak, unit) {
  const x = Math.max(peak / unit, 0) * 1.1 || 1;
  const pow = 10 ** Math.floor(Math.log10(x));
  return [1, 2, 4, 5, 8, 10].map((m) => m * pow).find((v) => v >= x) * unit;
}

function areaChart(box, { times, series, from, to, step, max = null, unit = 1, fmt, stacked = false, fails = null, title, legend = series.length > 1 }) {
  const known = series.some((s) => s.values.some((v) => v !== null)) || (fails && fails.some((f) => f > 0));
  if (!times.length || !known) {
    box.replaceChildren(el('p', { class: 'empty' }, t('Pas encore de mesure sur cette période.')));
    return;
  }
  const W = Math.max(box.clientWidth || 520, 260), H = 190, L = 58, R = 8, T = 8, B = 22;

  const base = times.map(() => 0);
  const layers = series.map((s) => s.values.map((v, i) => {
    if (v === null) return null;
    const low = stacked ? base[i] : 0;
    if (stacked) base[i] += v;
    return [low, low + v];
  }));
  let top = max;
  if (!top) top = niceMax(Math.max(0, ...layers.flatMap((l) => l.map((p) => (p ? p[1] : 0)))), unit);

  const x = (t) => Math.max(L, L + ((t - from) / (to - from)) * (W - L - R));
  const y = (v) => T + (1 - Math.min(Math.max(v, 0), top) / top) * (H - T - B);
  const svg = el('svg:svg', { viewBox: `0 0 ${W} ${H}`, width: W, height: H, class: 'chart', role: 'img', tabindex: 0, 'aria-label': title });

  for (let i = 0; i <= 4; i++) {
    const v = (top * i) / 4;
    svg.append(el('svg:line', { x1: L, x2: W - R, y1: y(v), y2: y(v), class: i === 0 ? 'axis' : 'grid' }),
      el('svg:text', { x: L - 6, y: y(v) + 4, 'text-anchor': 'end' }, fmt(v, true)));
  }
  const long = to - from > 2 * 86400;
  const ticks = W < 420 ? 3 : 6;
  for (let i = 0; i <= ticks; i++) {
    const t = from + ((to - from) * i) / ticks;
    const d = new Date(t * 1000);
    const label = long ? d.toLocaleDateString(LOCALE, { day: '2-digit', month: '2-digit' })
      : d.toLocaleTimeString(LOCALE, { hour: '2-digit', minute: '2-digit' });
    svg.append(el('svg:text', { x: x(t), y: H - 6, 'text-anchor': i === 0 ? 'start' : i === ticks ? 'end' : 'middle' }, label));
  }

  series.forEach((s, k) => {
    const runs = [];
    let run = null;
    layers[k].forEach((p, i) => {
      if (!p) { run = null; return; }
      if (!run || times[i] - times[run[run.length - 1]] > step * 1.6) runs.push(run = []);
      run.push(i);
    });
    for (const r of runs) {
      if (r.length === 1) {
        svg.append(el('svg:circle', { cx: x(times[r[0]]), cy: y(layers[k][r[0]][1]), r: 2.5, fill: s.color }));
        continue;
      }
      const point = (i, side) => x(times[i]).toFixed(1) + ' ' + y(layers[k][i][side]).toFixed(1);
      const line = 'M' + r.map((i) => point(i, 1)).join('L');
      svg.append(el('svg:path', { d: line + 'L' + r.slice().reverse().map((i) => point(i, 0)).join('L') + 'Z', fill: s.color, class: stacked ? 'area stacked' : 'area' }),
        el('svg:path', { d: line, stroke: s.color, class: 'line' }));
    }
  });
  if (fails) {
    fails.forEach((f, i) => {
      if (f > 0) svg.append(el('svg:rect', { x: Math.min(x(times[i]), W - R - 3), y: y(0) - 8, width: 3, height: 8, rx: 1, class: 'failmark' }));
    });
  }

  const cross = el('svg:line', { y1: T, y2: H - B, class: 'cross', visibility: 'hidden' });
  svg.append(cross);
  let index = times.length - 1;
  const select = (i, clientX, clientY) => {
    index = Math.min(Math.max(i, 0), times.length - 1);
    const px = x(times[index]);
    cross.setAttribute('x1', px); cross.setAttribute('x2', px); cross.setAttribute('visibility', 'visible');
    let rows = series.map((s) => ({ color: s.color, name: s.name, value: s.values[index] })).filter((r) => r.value !== null);
    const total = rows.reduce((a, r) => a + r.value, 0);
    if (stacked) rows.sort((a, b) => b.value - a.value);
    rows = rows.map((r) => ({ ...r, value: fmt(r.value) }));
    if (stacked && rows.length > 1) rows.push({ name: t('Total'), value: fmt(total) });
    if (fails && fails[index] > 0) rows.push({ color: 'var(--bad)', name: t('échec(s)'), value: String(fails[index]) });
    if (!rows.length) rows.push({ name: '', value: t('Aucune mesure') });
    const box2 = svg.getBoundingClientRect();
    showTooltip(clientX ?? box2.left + (px / W) * box2.width, clientY ?? box2.top + 40, dateTime(times[index]), rows);
  };
  const clear = () => { cross.setAttribute('visibility', 'hidden'); hideTooltip(); };
  svg.addEventListener('pointermove', (e) => {
    const r = svg.getBoundingClientRect();
    const t = from + ((((e.clientX - r.left) / r.width) * W - L) / (W - L - R)) * (to - from);
    let best = 0;
    for (let i = 1; i < times.length; i++) if (Math.abs(times[i] - t) < Math.abs(times[best] - t)) best = i;
    select(best, e.clientX, e.clientY);
  });
  svg.addEventListener('pointerleave', clear);
  svg.addEventListener('blur', clear);
  svg.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      select(index + (e.key === 'ArrowLeft' ? -1 : 1));
    }
  });

  const keys = legend ? el('div', { class: 'keys' }, series.map((s) => {
    const key = el('span', { class: 'key' });
    key.style.background = s.color;
    return el('span', {}, key, s.name);
  })) : null;

  const holder = el('div', { class: 'scroll' });
  const fill = () => {
    const last = times.map((t, i) => i).reverse().slice(0, 200);
    holder.replaceChildren(el('table', {},
      el('thead', {}, el('tr', {}, el('th', {}, t('Date')), series.map((s) => el('th', {}, s.name)), fails ? el('th', {}, t('Échecs')) : null)),
      el('tbody', {}, last.map((i) => el('tr', {}, el('td', {}, dateTime(times[i])),
        series.map((s) => el('td', {}, s.values[i] === null ? '—' : fmt(s.values[i]))),
        fails ? el('td', {}, String(fails[i])) : null)))));
  };
  const open = box.querySelector('details')?.open;
  const table = el('details', { open, ontoggle: (e) => { if (e.target.open) fill(); } }, el('summary', {}, t('Voir en tableau')), holder);
  if (open) fill();
  box.replaceChildren(...[svg, keys, table].filter(Boolean));
}
