// The Generations tab: uPlot line charts of the GenerationStats per
// generation (evolution solid, control runs dashed) and the population
// composition as a stacked area.
import { useEffect, useRef, useState } from 'preact/hooks';
import uPlot from 'uplot';
import 'uplot/dist/uPlot.min.css';
import { getJSON } from '../net/api';
import type { GenerationStats } from '../state/events';
import { useCtx, useStoreTick } from './common';

interface ControlRun { run_id: string; arm: string; generations: { generation: number; ended: boolean; stats: GenerationStats }[] }

type Metric = { key: keyof GenerationStats; label: string; fmt: (v: number) => string };
const METRICS: Metric[] = [
  { key: 'cost_per_merged_ticket', label: 'Cost per merged ticket (credits)', fmt: (v) => v.toFixed(0) },
  { key: 'escaped_bugs_per_merged_ticket', label: 'Escaped bugs per merged ticket', fmt: (v) => v.toFixed(2) },
  { key: 'completion', label: 'Completion', fmt: (v) => `${Math.round(v * 100)}%` },
  { key: 'heldout_pass_rate', label: 'Held-out pass rate', fmt: (v) => `${Math.round(v * 100)}%` },
  { key: 'heldout_cost_per_pass', label: 'Held-out cost per pass (credits)', fmt: (v) => v.toFixed(0) },
];
const CONTROL_COLORS = ['#c678dd', '#56b6c2', '#e5c07b'];
const MODEL_COLORS = ['#61afef', '#e5c07b', '#98c379', '#c678dd', '#e06c75', '#56b6c2', '#d19a66', '#abb2bf'];

export function GenerationsTab() {
  const { store, server } = useCtx();
  useStoreTick(store, 500);
  const [controls, setControls] = useState<ControlRun[]>([]);
  const ended = store.state.generations.filter((g) => g.ended && g.stats);
  useEffect(() => {
    if (!server?.run_id) return;
    getJSON<{ controls?: ControlRun[] }>('/api/generations?include=control').then((r) => setControls(r.controls ?? [])).catch(() => setControls([]));
  }, [server?.run_id, ended.length]);
  if (ended.length === 0) return <p class="empty">No generation has ended yet.</p>;
  const xs = ended.map((g) => g.generation);
  return (
    <div class="generations">
      <table class="grid">
        <thead><tr><th>gen</th>{METRICS.map((m) => <th key={m.key} class="num">{m.label}</th>)}</tr></thead>
        <tbody>
          {ended.map((g) => (
            <tr key={g.generation}><td>{g.generation}</td>{METRICS.map((m) => <td key={m.key} class="num">{m.fmt(g.stats![m.key] as number)}</td>)}</tr>
          ))}
        </tbody>
      </table>
      {METRICS.map((m) => {
        const series: Line[] = [{ label: 'evolution', values: ended.map((g) => g.stats![m.key] as number), color: '#61afef', dash: false }];
        controls.forEach((c, i) => series.push({
          label: c.arm, dash: true, color: CONTROL_COLORS[i % CONTROL_COLORS.length]!,
          values: xs.map((x) => { const g = c.generations.find((cg) => cg.generation === x && cg.ended); return g ? (g.stats[m.key] as number) : null; }),
        }));
        return <Chart key={m.key} title={m.label} xs={xs} series={series} />;
      })}
      <Composition />
    </div>
  );
}

interface Line { label: string; values: (number | null)[]; color: string; dash: boolean; fill?: string }

function Chart({ title, xs, series, stacked }: { title: string; xs: number[]; series: Line[]; stacked?: boolean }) {
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!el.current) return;
    const width = Math.max(260, el.current.clientWidth || 360);
    const opts: uPlot.Options = {
      title, width, height: 170,
      scales: { x: { time: false } },
      axes: [{ stroke: '#9aa3b5', grid: { stroke: '#2c313c' }, incrs: [1], values: (_u, v) => v.map((x) => `g${x}`) },
        { stroke: '#9aa3b5', grid: { stroke: '#2c313c' }, size: 50 }],
      legend: { show: true },
      series: [{ label: 'generation' }, ...series.map((s) => ({
        label: s.label, stroke: s.color, width: 2, dash: s.dash ? [6, 4] : undefined, fill: s.fill, points: { show: true, size: 5 },
        spanGaps: true,
      }))],
    };
    const data = [xs, ...series.map((s) => s.values)] as uPlot.AlignedData;
    const plot = new uPlot(opts, data, el.current);
    return () => plot.destroy();
  }, [title, JSON.stringify(xs), JSON.stringify(series), stacked]);
  return <div class="chart" ref={el} />;
}

/** Composition stacks the population by model across generations. */
function Composition() {
  const { store } = useCtx();
  const gens = store.state.generations.filter((g) => g.stats);
  const models = [...new Set(gens.flatMap((g) => Object.keys(g.stats!.population_composition ?? {})))].sort();
  if (models.length === 0) return null;
  const xs = gens.map((g) => g.generation);
  const cum = xs.map(() => 0);
  const series: Line[] = models.map((m, k) => {
    const values = gens.map((g, i) => (cum[i] = cum[i]! + (g.stats!.population_composition[m] ?? 0)));
    const color = MODEL_COLORS[k % MODEL_COLORS.length]!;
    return { label: m, values, color, dash: false, fill: `${color}55` };
  });
  // Drawn top-down so the smaller cumulative areas paint over the larger ones.
  return <Chart title="Population composition (stacked, by model)" xs={xs} series={series.reverse()} stacked />;
}
