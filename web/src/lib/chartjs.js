// Lazy loader for the self-hosted Chart.js build (web/assets/vendor/chartjs/).
// Chart.js is vendored (not fetched from a CDN) so the panel works offline; it
// is loaded only when the Monitor page needs a chart, like xterm.js.

const CHARTJS_SRC = '/assets/vendor/chartjs/chart.umd.js';

let loadPromise = null;

function loadScript(src) {
  return new Promise((resolve, reject) => {
    const existing = document.querySelector(`script[src="${src}"]`);
    if (existing) {
      if (existing.dataset.loaded === '1') {
        resolve();
        return;
      }
      existing.addEventListener('load', () => resolve(), { once: true });
      existing.addEventListener('error', () => reject(new Error(`Failed to load ${src}`)), { once: true });
      return;
    }
    const s = document.createElement('script');
    s.src = src;
    s.async = false;
    s.addEventListener(
      'load',
      () => {
        s.dataset.loaded = '1';
        resolve();
      },
      { once: true }
    );
    s.addEventListener('error', () => reject(new Error(`Failed to load ${src}`)), { once: true });
    document.head.appendChild(s);
  });
}

/** Resolves with the global Chart constructor (window.Chart). */
export function ensureChartJs() {
  if (typeof window === 'undefined') {
    return Promise.reject(new Error('No window'));
  }
  if (window.Chart) return Promise.resolve(window.Chart);
  if (!loadPromise) {
    loadPromise = loadScript(CHARTJS_SRC)
      .then(() => {
        if (!window.Chart) throw new Error('chart.umd.js did not expose window.Chart');
        return window.Chart;
      })
      .catch((err) => {
        loadPromise = null;
        throw err;
      });
  }
  return loadPromise;
}
