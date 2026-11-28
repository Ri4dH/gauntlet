// App lays out the top bar, the office canvas, the panels and the bottom
// bar, follows the server (GET /api/state, WS /ws/events) and wires the
// canvas to the panels. ?clip=<from>-<to> autoplays a range on a clean,
// full-window canvas for screen recordings.
import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import { EventStream, getJSON, postJSON, type ServerState, type StreamStatus } from '../net/api';
import { SPEEDS, type Speed, type Store } from '../state/store';
import { agentMetrics, credits, type Finished } from '../state/views';
import { Director } from '../world/director';
import { Office } from '../world/office';
import type { Summary } from '../world/readouts';
import { AgentTab } from './agent';
import { AppCtx, TABS, useStoreTick, type Ctx, type Tab } from './common';
import { GenerationsTab } from './generations';
import { LeaderboardTab } from './leaderboard';
import { LineageTab } from './lineage';
import { TicketsTab } from './tickets';
import { Scrubber, TopBar } from './topbar';
import { CommandBar } from './workspace';

export interface Params { clip: [number, number] | null; speed: Speed | null; reducedMotion: boolean }

export function parseParams(search: string): Params {
  const q = new URLSearchParams(search);
  const m = /^(\d+)-(\d+)$/.exec(q.get('clip') ?? '');
  const clip: [number, number] | null = m && Number(m[1]) < Number(m[2]) ? [Number(m[1]), Number(m[2])] : null;
  const sp = Number(q.get('speed'));
  const speed = (SPEEDS as readonly number[]).includes(sp) ? (sp as Speed) : null;
  const reducedMotion = q.get('motion') === 'reduced' || window.matchMedia?.('(prefers-reduced-motion: reduce)').matches === true;
  return { clip, speed, reducedMotion };
}

declare global {
  /** __gauntlet exposes the store and what the canvas has drawn, for the
   * replay acceptance test (web/e2e) and for debugging. */
  interface Window {
    __gauntlet?: { store: Store; director: Director | null; coverage: Record<string, number>; clipDone: boolean;
      seasonMetrics: (agentId: string) => Finished };
  }
}

const TAB_LABELS: Record<Tab, string> = { agent: 'Agent', tickets: 'Tickets', leaderboard: 'Leaderboard', generations: 'Generations', lineage: 'Lineage' };

export function App({ store, params }: { store: Store; params: Params }) {
  const [server, setServer] = useState<ServerState | null>(null);
  const [stream, setStream] = useState<StreamStatus>('closed');
  const [tab, setTab] = useState<Tab>('agent');
  const [agentId, setAgentId] = useState('');
  const [ticketId, setTicketId] = useState('');
  const [genomeId, setGenomeId] = useState('');
  const [summary, setSummary] = useState<Summary | null>(null);
  const [dismissed, setDismissed] = useState(false);
  const [tip, setTip] = useState<{ id: string; x: number; y: number } | null>(null);
  const [panelW, setPanelW] = useState(440);
  const host = useRef<HTMLDivElement>(null);
  const cmd = useRef<HTMLInputElement>(null);
  const serverRef = useRef<ServerState | null>(null);
  serverRef.current = server;
  const palette = useMemo(() => ({ families: server?.model_families ?? {}, colors: server?.family_colors ?? {} }),
    [server?.model_families, server?.family_colors]);
  const paletteRef = useRef(palette);
  paletteRef.current = palette;
  const clip = params.clip;
  window.__gauntlet ??= { store, director: null, coverage: {}, clipDone: false,
    seasonMetrics: (id) => agentMetrics(store.state, id, 'season') };

  // The canvas and its director.
  useEffect(() => {
    const office = new Office();
    let stopped = false;
    let unsubscribe = () => {};
    void office.init(host.current!).then(() => {
      if (stopped) return;
      const d = new Director(office, store, () => paletteRef.current);
      d.reducedMotion = params.reducedMotion;
      d.coverage = window.__gauntlet!.coverage;
      d.onSummary = (s) => { setSummary(s); setDismissed(false); };
      d.onAgentClick = (id) => { setAgentId(id); setTab('agent'); };
      d.onHover = (id, x, y) => setTip(id ? { id, x, y } : null);
      office.onTicketClick = (id) => { setTicketId(id); setTab('tickets'); };
      window.__gauntlet!.director = d;
      unsubscribe = store.subscribe((b) => d.onBatch(b.events, b.reset));
      d.sync();
      office.app.ticker.add((t) => {
        const dt = Math.min(t.deltaMS, 100);
        try {
          store.tick(dt);
          d.update(dt);
        } catch (err) {
          console.error('frame failed:', err); // keep animating; the error is visible in the console
        }
        if (clip && !window.__gauntlet!.clipDone && store.stopAt > 0 && store.cursor >= store.stopAt) window.__gauntlet!.clipDone = true;
      });
    });
    return () => {
      stopped = true;
      unsubscribe();
    };
  }, [store]);

  // Follow the server: its state every 2 s, and the event stream of its run.
  useEffect(() => {
    let stopped = false;
    let es: EventStream | null = null;
    let runId = '';
    let timer = 0;
    const poll = async () => {
      try {
        const st = await getJSON<ServerState>('/api/state');
        if (stopped) return;
        setServer(st);
        if (st.run_id && st.run_id !== runId) {
          es?.stop();
          if (runId) store.reset();
          runId = st.run_id;
          if (st.status === 'replay' || clip) {
            store.mode = 'replay';
            store.speed = params.speed ?? (clip ? 1 : 4);
            store.playing = !clip;
          } else {
            store.catchUpTo = st.season?.last_seq ?? 0;
          }
          es = new EventStream(() => store.lastSeq + 1, (e) => store.ingest(e), setStream);
          es.start();
        }
      } catch {
        /* the server is unreachable: try again */
      }
      if (!stopped) timer = window.setTimeout(() => void poll(), 2000);
    };
    void poll();
    return () => {
      stopped = true;
      es?.stop();
      clearTimeout(timer);
    };
  }, [store]);

  // ?clip: once the range is loaded, seek to its start and play it.
  useEffect(() => {
    if (!clip) return;
    const id = window.setInterval(() => {
      const last = serverRef.current?.season?.last_seq ?? 0;
      if (last === 0 || store.log.length < Math.min(clip[1], last)) return;
      clearInterval(id);
      store.seek(clip[0] - 1);
      store.stopAt = Math.min(clip[1], store.log.length);
      store.setPlaying(true);
    }, 100);
    return () => clearInterval(id);
  }, [store]);

  // Keyboard shortcuts: 1–5 tabs, space play/pause, / the command bar.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.target as HTMLElement | null)?.closest?.('input, textarea, select') || e.metaKey || e.ctrlKey || e.altKey) return;
      const n = Number(e.key);
      if (n >= 1 && n <= 5) setTab(TABS[n - 1]!);
      else if (e.key === ' ') {
        e.preventDefault();
        const st = serverRef.current?.status;
        if (store.mode === 'replay') store.setPlaying(!store.playing);
        else if (st === 'running') void postJSON('/api/season/pause').catch(() => {});
        else if (st === 'paused') void postJSON('/api/season/resume').catch(() => {});
      } else if (e.key === '/') {
        e.preventDefault();
        cmd.current?.focus();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [store]);

  const ctx: Ctx = {
    store, server, palette, tab, setTab, agentId, selectAgent: (id) => { setAgentId(id); setTab('agent'); },
    ticketId, selectTicket: (id) => { setTicketId(id); if (id) setTab('tickets'); },
    genomeId, selectGenome: (id) => { setGenomeId(id); setTab('lineage'); },
  };
  const workspace = (server?.mode ?? store.state.season.mode) === 'workspace';
  const startDrag = (e: MouseEvent) => {
    e.preventDefault();
    const move = (m: MouseEvent) => setPanelW(Math.max(320, Math.min(900, window.innerWidth - m.clientX)));
    const up = () => { window.removeEventListener('mousemove', move); window.removeEventListener('mouseup', up); };
    window.addEventListener('mousemove', move);
    window.addEventListener('mouseup', up);
  };
  return (
    <AppCtx.Provider value={ctx}>
      <div class={`app${clip ? ' clip' : ''}`} style={{ gridTemplateColumns: clip ? '1fr' : `1fr 6px ${panelW}px` }}>
        {!clip && <TopBar stream={stream} />}
        <main class="canvas-wrap">
          <div class="canvas-host" ref={host} />
          {summary && !dismissed && <SummaryCard s={summary} onClose={() => setDismissed(true)} />}
          {tip && !clip && <Tooltip id={tip.id} x={tip.x} y={tip.y} />}
          {!server && <div class="overlay-msg">Connecting to the Gauntlet server…</div>}
          {server && !server.run_id && <div class="overlay-msg">No season is loaded. {server.status === 'idle' ? 'Press ▶ to start one.' : ''}</div>}
        </main>
        {!clip && <div class="drag" onMouseDown={startDrag} role="separator" aria-orientation="vertical" aria-label="resize panels" />}
        {!clip && (
          <aside class="panels">
            <nav class="tabs" role="tablist">
              {TABS.map((t, i) => (
                <button key={t} role="tab" aria-selected={tab === t} class={tab === t ? 'on' : ''} onClick={() => setTab(t)} title={`${TAB_LABELS[t]} (${i + 1})`}>
                  {TAB_LABELS[t]}{t === 'tickets' && <AwaitingBadge />}
                </button>
              ))}
            </nav>
            <section class="panel" role="tabpanel">
              {tab === 'agent' && <AgentTab />}
              {tab === 'tickets' && <TicketsTab />}
              {tab === 'leaderboard' && <LeaderboardTab />}
              {tab === 'generations' && <GenerationsTab />}
              {tab === 'lineage' && <LineageTab />}
            </section>
          </aside>
        )}
        {!clip && (
          <footer class="bottombar">
            {workspace && <CommandBar inputRef={cmd} />}
            {store.mode === 'replay' && <Scrubber />}
          </footer>
        )}
      </div>
    </AppCtx.Provider>
  );
}

function AwaitingBadge() {
  const { store } = { store: window.__gauntlet!.store };
  useStoreTick(store, 500);
  const n = Object.values(store.state.attempts).filter((a) => a.state === 'awaiting_user').length;
  return n > 0 ? <span class="badge warn" aria-label={`${n} awaiting you`}>{n}</span> : null;
}

const delta = (now: number, prev: number | undefined, lowerIsBetter: boolean, fmt: (v: number) => string) => {
  if (prev === undefined) return null;
  const d = now - prev;
  if (Math.abs(d) < 1e-9) return <span class="muted"> (=)</span>;
  const good = lowerIsBetter ? d < 0 : d > 0;
  return <span class={good ? 'good' : 'bad'}> ({d > 0 ? '+' : '−'}{fmt(Math.abs(d))})</span>;
};

function SummaryCard({ s, onClose }: { s: Summary; onClose: () => void }) {
  const pctf = (v: number) => `${Math.round(v * 100)}%`;
  return (
    <div class="summary-card" role="dialog" aria-label={`generation ${s.generation} summary`}>
      <button class="close" onClick={onClose} aria-label="dismiss">×</button>
      <h2>Generation {s.generation}</h2>
      <table class="kv">
        <tbody>
          <tr><th>completion</th><td>{pctf(s.completion)}{delta(s.completion, s.prev?.completion, false, pctf)}</td></tr>
          <tr><th>cost per merged ticket</th><td>{credits(s.costPerMerged)}c{delta(s.costPerMerged, s.prev?.costPerMerged, true, credits)}</td></tr>
          <tr><th>escaped bugs per merged</th><td>{s.escapedPerMerged.toFixed(2)}{delta(s.escapedPerMerged, s.prev?.escapedPerMerged, true, (v) => v.toFixed(2))}</td></tr>
          <tr><th>eliminated</th><td>{s.eliminated.length ? s.eliminated.join(', ') : 'nobody'}</td></tr>
        </tbody>
      </table>
    </div>
  );
}

function Tooltip({ id, x, y }: { id: string; x: number; y: number }) {
  const store = window.__gauntlet!.store;
  const a = store.state.agents[id];
  if (!a) return null;
  const at = store.state.attempts[a.currentAttempt];
  const step = at?.steps[at.steps.length - 1];
  return (
    <div class="tooltip" style={{ left: `${x}px`, top: `${y}px` }}>
      <strong>{a.name}</strong> · {a.model}<br />
      balance {credits(a.balance)}c · {a.state}
      {step && <><br />{step.kind}: {step.label}</>}
    </div>
  );
}
