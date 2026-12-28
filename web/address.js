'use strict';

function isLanHost(host) {
  const h = String(host).toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '');
  if (h === 'localhost' || h.endsWith('.localhost') || h.endsWith('.local')) return true;
  const m = h.match(/^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/);
  if (m) {
    const a = +m[1], b = +m[2];
    return a === 10 || a === 127 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168) || (a === 169 && b === 254);
  }
  if (h.includes(':')) {
    if (h.startsWith('fd7a:115c:a1e0')) return false;
    return h === '::1' || /^f[cd]/.test(h) || h.startsWith('fe80');
  }
  return false;
}

function pickURL(card, lan) {
  return (lan ? card.urlLan : card.urlTs) || (lan ? card.urlTs : card.urlLan);
}

if (typeof module !== 'undefined') module.exports = { isLanHost, pickURL };
