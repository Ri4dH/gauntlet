// Shared pieces of the panels: the store subscription hook, chips, the
// sparkline and small formatting components.
import type { ComponentChildren } from 'preact';
import { createContext } from 'preact';
import { useContext, useEffect, useState } from 'preact/hooks';
import type { ServerState } from '../net/api';
import type { Agent } from '../state/model';
import type { Store } from '../state/store';
import { colorOf, familyOf, type Palette } from '../state/views';

export type Tab = 'agent' | 'tickets' | 'leaderboard' | 'generations' | 'lineage';
export const TABS: Tab[] = ['agent', 'tickets', 'leaderboard', 'generations', 'lineage'];

/** Ctx is what every panel can reach: the store, the server's state and the selection. */
export interface Ctx {
  store: Store;
  server: ServerState | null;
  palette: Palette;
  tab: Tab;
  setTab: (t: Tab) => void;
  agentId: string;
  selectAgent: (id: string) => void;
  ticketId: string;
  selectTicket: (id: string) => void;
  genomeId: string;
  selectGenome: (id: string) => void;
}

export const AppCtx = createContext<Ctx | null>(null);

export function useCtx(): Ctx {
  const c = useContext(AppCtx);
  if (!c) throw new Error('no app context');
  return c;
}

/** useStoreTick re-renders at most every `ms` while the store changes. */
export function useStoreTick(store: Store, ms = 150): number {
  const [v, setV] = useState(store.version);
  useEffect(() => {
    let timer = 0;
    let last = 0;
    const un = store.subscribe(() => {
      if (timer) return;
      const wait = Math.max(0, last + ms - performance.now());
      timer = window.setTimeout(() => {
        timer = 0;
        last = performance.now();
        setV(store.version);
      }, wait);
    });
    return () => {
      un();
      clearTimeout(timer);
    };
  }, [store, ms]);
  return v;
}

export function ModelChip({ model }: { model: string }) {
  const { palette } = useCtx();
  return (
    <span class="chip model" style={{ borderColor: colorOf(palette, model) }} title={`family: ${familyOf(palette, model)}`}>
      <span class="dot" style={{ background: colorOf(palette, model) }} />
      {model}
    </span>
  );
}

export function AgentLink({ id }: { id: string }) {
  const { store, selectAgent, palette } = useCtx();
  const a: Agent | undefined = store.state.agents[id];
  if (!a) return <span class="muted">{id || '—'}</span>;
  return (
    <a href="#" class={`agent-link${a.alive ? '' : ' gone'}`} onClick={(e) => { e.preventDefault(); selectAgent(id); }}>
      <span class="avatar" style={{ background: colorOf(palette, a.model) }}>{a.name.slice(0, 1).toUpperCase()}</span>
      {a.name}
    </a>
  );
}

export function TicketLink({ id }: { id: string }) {
  const { selectTicket } = useCtx();
  if (!id) return <span class="muted">—</span>;
  return <a href="#" onClick={(e) => { e.preventDefault(); selectTicket(id); }}>{id}</a>;
}

export function Sparkline({ points, width = 220, height = 36 }: { points: [number, number][]; width?: number; height?: number }) {
  if (points.length < 2) return <svg class="spark" width={width} height={height} aria-label="balance sparkline" />;
  const xs = points.map((p) => p[0]), ys = points.map((p) => p[1]);
  const x0 = Math.min(...xs), x1 = Math.max(...xs), y0 = Math.min(0, ...ys), y1 = Math.max(...ys);
  const sx = (x: number) => ((x - x0) / Math.max(1, x1 - x0)) * (width - 2) + 1;
  const sy = (y: number) => height - 1 - ((y - y0) / Math.max(1, y1 - y0)) * (height - 2);
  const d = points.map((p, i) => `${i ? 'L' : 'M'}${sx(p[0]).toFixed(1)},${sy(p[1]).toFixed(1)}`).join('');
  return (
    <svg class="spark" width={width} height={height} aria-label="balance sparkline">
      {y0 < 0 && <line x1={0} x2={width} y1={sy(0)} y2={sy(0)} class="zero" />}
      <path d={d} />
    </svg>
  );
}

export function Section({ title, children, open = true }: { title: string; children: ComponentChildren; open?: boolean }) {
  return (
    <details class="section" open={open}>
      <summary>{title}</summary>
      {children}
    </details>
  );
}

export function KV({ rows }: { rows: [string, ComponentChildren][] }) {
  return (
    <table class="kv">
      <tbody>
        {rows.map(([k, v]) => (
          <tr key={k}>
            <th>{k}</th>
            <td>{v}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export const Dots = ({ n, of = 5 }: { n: number; of?: number }) => (
  <span class="dots" aria-label={`difficulty ${n} of ${of}`}>{'●'.repeat(n)}<span class="muted">{'○'.repeat(Math.max(0, of - n))}</span></span>
);

export const fmtUSD = (usd: number, d = 2): string => `$${usd.toFixed(d)}`;
export const fmtNum = (n: number, d = 2): string => (Number.isInteger(n) ? n.toLocaleString('en-US') : n.toFixed(d));
