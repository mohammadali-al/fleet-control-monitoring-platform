import { forwardRef, memo, useEffect, useImperativeHandle, useRef, useState } from 'react';
import { ensureChartJs } from '../lib/chartjs';
import { useTheme } from '../lib/theme';
import {
  PROBE_ORDER,
  RT_BANDS,
  agentCssVar,
  createMonitorChart,
  probeDash,
  probeLabel,
  readPalette,
  wheelPanPixels,
} from '../lib/monitorChart';

/**
 * The themed colours Chart.js needs. Re-read after a theme switch, once the
 * data-theme attribute has been applied (the provider sets it in an effect).
 */
export function useChartPalette() {
  const { theme } = useTheme();
  const [palette, setPalette] = useState(readPalette);
  useEffect(() => {
    const id = window.requestAnimationFrame(() => setPalette(readPalette()));
    return () => window.cancelAnimationFrame(id);
  }, [theme]);
  return palette;
}

/**
 * Canvas chart (vendored Chart.js) for the Monitor page. Pure view: the page
 * builds `datasets` with buildDatasets() and passes the axes/format props.
 * The ref exposes area() (the inner plot rectangle) for DOM layers that must
 * line up with it (command overlay, history brush).
 */
export const MonitorChart = memo(
  forwardRef(function MonitorChart(
    { datasets, palette, xMin, xMax, xFormat, xTitle, yTitle, yFormat, ySuggestedMax, yMax, thresholds, fmt, onTip, label, onPan, navigationDescription },
    ref
  ) {
    const canvasRef = useRef(null);
    const ctlRef = useRef(null);
    const onTipRef = useRef(onTip);
    const fmtRef = useRef(fmt);
    const navigationRef = useRef(null);
    navigationRef.current = { onPan, xMin, xMax };
    const [ready, setReady] = useState(false);
    const [loadError, setLoadError] = useState('');
    onTipRef.current = onTip;
    fmtRef.current = fmt;

    useImperativeHandle(ref, () => ({ area: () => ctlRef.current?.area() || null }), []);

    useEffect(() => {
      let cancelled = false;
      ensureChartJs()
        .then((Chart) => {
          if (cancelled || !canvasRef.current) return;
          ctlRef.current = createMonitorChart(Chart, canvasRef.current, {
            onTip: (t) => {
              if (t && canvasRef.current?.dataset.dragging) return;
              onTipRef.current?.(t);
            },
          });
          setReady(true);
        })
        .catch((err) => {
          if (!cancelled) setLoadError(err.message || 'Chart library failed to load');
        });
      return () => {
        cancelled = true;
        if (ctlRef.current) ctlRef.current.destroy();
        ctlRef.current = null;
        setReady(false);
      };
    }, []);

    useEffect(() => {
      if (!ready || !ctlRef.current) return;
      const model = {
        datasets,
        xMin,
        xMax,
        xFormat,
        xTitle,
        yTitle,
        yFormat,
        ySuggestedMax,
        yMax,
        thresholds: !!thresholds,
        palette,
        fmt: { time: (ms) => fmtRef.current.time(ms), value: (v) => fmtRef.current.value(v), footer: (ms) => fmtRef.current.footer?.(ms) },
      };
      ctlRef.current.update(model);
    }, [ready, datasets, palette, xMin, xMax, xFormat, xTitle, yTitle, yFormat, ySuggestedMax, yMax, thresholds]);

    // Live opts into navigation. History keeps its own semantic zoom handlers.
    useEffect(() => {
      const canvas = canvasRef.current;
      if (!ready || !canvas || !onPan) return undefined;
      let drag = null;
      let frame = 0;
      let pendingMs = 0;
      const width = () => ctlRef.current?.area()?.width || 0;
      const queue = (deltaMs) => {
        pendingMs += deltaMs;
        if (frame) return;
        frame = window.requestAnimationFrame(() => {
          frame = 0;
          const delta = pendingMs;
          pendingMs = 0;
          navigationRef.current.onPan?.(delta, width());
        });
      };
      const hideTip = () => ctlRef.current?.hideTip();
      const down = (e) => {
        if (!e.isPrimary || e.button !== 0 || !width()) return;
        const a = ctlRef.current.area();
        const rect = canvas.getBoundingClientRect();
        if (e.clientX - rect.left < a.left || e.clientX - rect.left > a.right ||
            e.clientY - rect.top < a.top || e.clientY - rect.top > a.bottom) return;
        drag = { id: e.pointerId, x: e.clientX, y: e.clientY, lastX: e.clientX, moving: false };
        canvas.setPointerCapture(e.pointerId);
      };
      const move = (e) => {
        if (!drag || e.pointerId !== drag.id) return;
        if (!drag.moving) {
          const dx = Math.abs(e.clientX - drag.x);
          const dy = Math.abs(e.clientY - drag.y);
          if (dx < 5 || dx < dy) return;
          drag.moving = true;
          canvas.dataset.dragging = '1';
        }
        hideTip();
        const nav = navigationRef.current;
        queue(-(e.clientX - drag.lastX) * (nav.xMax - nav.xMin) / width());
        drag.lastX = e.clientX;
      };
      const end = (e) => {
        if (!drag || e.pointerId !== drag.id) return;
        const id = drag.id;
        drag = null;
        delete canvas.dataset.dragging;
        if (canvas.hasPointerCapture(id)) canvas.releasePointerCapture(id);
      };
      const wheel = (e) => {
        const pixels = wheelPanPixels(e, width());
        if (!pixels || !width()) return;
        e.preventDefault();
        hideTip();
        const nav = navigationRef.current;
        queue(pixels * (nav.xMax - nav.xMin) / width());
      };
      const key = (e) => {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
        e.preventDefault();
        hideTip();
        const nav = navigationRef.current;
        queue((nav.xMax - nav.xMin) * (e.key === 'ArrowLeft' ? -0.25 : 0.25));
      };
      canvas.addEventListener('pointerdown', down);
      canvas.addEventListener('pointermove', move);
      canvas.addEventListener('pointerup', end);
      canvas.addEventListener('pointercancel', end);
      canvas.addEventListener('lostpointercapture', end);
      canvas.addEventListener('wheel', wheel, { passive: false });
      canvas.addEventListener('keydown', key);
      return () => {
        if (frame) window.cancelAnimationFrame(frame);
        if (drag) end({ pointerId: drag.id });
        canvas.removeEventListener('pointerdown', down);
        canvas.removeEventListener('pointermove', move);
        canvas.removeEventListener('pointerup', end);
        canvas.removeEventListener('pointercancel', end);
        canvas.removeEventListener('lostpointercapture', end);
        canvas.removeEventListener('wheel', wheel);
        canvas.removeEventListener('keydown', key);
      };
    }, [ready, !!onPan]);

    return (
      <>
        <canvas ref={canvasRef} role="img" aria-label={label} tabIndex={onPan ? 0 : undefined}
          aria-describedby={onPan ? navigationDescription : undefined} data-navigable={onPan ? '1' : undefined} />
        {loadError && (
          <div className="chart-ph__label">
            <span>{loadError}</span>
          </div>
        )}
      </>
    );
  })
);

/**
 * Top-right legend: colours -> agents, line styles -> probe types, the response-time
 * threshold key (when `thresholds`), plus the two marker glyphs. Agent and probe entries are toggle buttons.
 */
export function ChartLegend({ agents, probes, hiddenAgents, hiddenProbes, onToggleAgent, onToggleProbe, thresholds }) {
  const orderedProbes = PROBE_ORDER.filter((p) => probes.includes(p)).concat(
    probes.filter((p) => !PROBE_ORDER.includes(p))
  );
  return (
    <div className="mchart-legend" role="group" aria-label="Chart legend">
      <span className="mchart-legend__group">
        <span className="mchart-legend__title">Agents</span>
        {agents.length === 0 && <span className="faint">none yet</span>}
        {agents.map((a) => (
          <button
            key={a.id}
            type="button"
            className="mchart-key"
            aria-pressed={!hiddenAgents.has(a.id)}
            data-idle={a.hasData ? undefined : '1'}
            title={`Show or hide ${a.id}${a.hasData ? '' : ' (no results yet)'}`}
            onClick={() => onToggleAgent(a.id)}
          >
            <span className="mchart-swatch" style={{ background: agentCssVar(a.idx) }} aria-hidden="true" />
            {a.id}
          </button>
        ))}
      </span>
      <span className="mchart-legend__group">
        <span className="mchart-legend__title">Probes</span>
        {orderedProbes.length === 0 && <span className="faint">none yet</span>}
        {orderedProbes.map((p) => (
          <button
            key={p}
            type="button"
            className="mchart-key"
            aria-pressed={!hiddenProbes.has(p)}
            title={`Show or hide ${probeLabel(p)}`}
            onClick={() => onToggleProbe(p)}
          >
            <svg className="mchart-line" width="30" height="8" viewBox="0 0 30 8" aria-hidden="true">
              <line
                x1="1"
                x2="29"
                y1="4"
                y2="4"
                stroke="currentColor"
                strokeWidth="2"
                strokeDasharray={probeDash(p).join(' ') || undefined}
              />
            </svg>
            {probeLabel(p)}
          </button>
        ))}
      </span>
      {thresholds && (
        <span className="mchart-legend__group" role="group" aria-label="Response time thresholds">
          <span className="mchart-legend__title">Response time</span>
          {RT_BANDS.map((b, i) => (
            <span key={b.label} className="mchart-rt">
              <span className="mchart-rt__dot" style={{ background: `var(--rt-${i + 1})` }} aria-hidden="true" />
              {b.label}
            </span>
          ))}
        </span>
      )}
      <span className="mchart-legend__group">
        <span className="mchart-mark mchart-mark--fail">
          <b aria-hidden="true">{'✕'}</b> failed
        </span>
        <span className="mchart-mark mchart-mark--warn">
          <b aria-hidden="true">{'◆'}</b> non-2xx
        </span>
      </span>
    </div>
  );
}
