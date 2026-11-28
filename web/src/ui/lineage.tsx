// The Lineage tab: a family tree with generations as rows. Nodes are
// genomes (colored by model family, sized by fitness rank, grayed when
// eliminated); hovering a child shows how it was bred; clicking a node shows
// the genome with its Export menu.
import { useState } from 'preact/hooks';
import { ApiError, download } from '../net/api';
import type { LineageNode } from '../state/model';
import { colorOf } from '../state/views';
import { AgentLink, ModelChip, useCtx, useStoreTick } from './common';

const ROW_H = 70, W = 560, PAD = 30;
const FORMATS: [string, string][] = [['yaml', 'YAML'], ['claude-md', 'CLAUDE.md'], ['agents-md', 'AGENTS.md'], ['skill', 'Skill']];

const lastFitness = (n: LineageNode): number => {
  const gens = Object.keys(n.fitness).map(Number);
  return gens.length ? n.fitness[Math.max(...gens)]! : 0;
};

export function LineageTab() {
  const { store, palette, genomeId, selectGenome } = useCtx();
  useStoreTick(store, 500);
  const [hover, setHover] = useState('');
  const nodes = Object.values(store.state.lineage).filter((n) => n.generationBorn > 0);
  if (nodes.length === 0) return <p class="empty">No genomes yet.</p>;
  const gens = [...new Set(nodes.map((n) => n.generationBorn))].sort((a, b) => a - b);
  const pos = new Map<string, { x: number; y: number; r: number }>();
  gens.forEach((g, row) => {
    const inRow = nodes.filter((n) => n.generationBorn === g)
      .sort((a, b) => (a.parents[0] ?? a.id).localeCompare(b.parents[0] ?? b.id) || a.id.localeCompare(b.id));
    const ranked = [...inRow].sort((a, b) => lastFitness(b) - lastFitness(a));
    inRow.forEach((n, i) => {
      const rank = ranked.indexOf(n);
      const r = inRow.length > 1 ? 5 + 6 * (1 - rank / (inRow.length - 1)) : 9;
      pos.set(n.id, { x: PAD + ((W - 2 * PAD) * (i + 0.5)) / inRow.length, y: PAD + row * ROW_H, r });
    });
  });
  const height = PAD * 2 + (gens.length - 1) * ROW_H;
  const edges = nodes.flatMap((n) => n.parents.filter((p) => p !== n.id && pos.has(p)).map((p) => ({ from: p, to: n.id })));
  const hovered = store.state.lineage[hover];
  const selected = store.state.lineage[genomeId];
  return (
    <div class="lineage">
      <svg viewBox={`0 0 ${W} ${height}`} width="100%" class="tree" role="img" aria-label="lineage tree">
        {gens.map((g, row) => <text key={g} x={4} y={PAD + row * ROW_H + 4} class="row-label">g{g}</text>)}
        {edges.map((e) => {
          const a = pos.get(e.from)!, b = pos.get(e.to)!;
          return <line key={`${e.from}-${e.to}`} x1={a.x} y1={a.y} x2={b.x} y2={b.y} class={e.to === hover ? 'edge hot' : 'edge'} />;
        })}
        {nodes.map((n) => {
          const p = pos.get(n.id)!;
          const tip = `${n.id} · ${n.model}${n.eliminatedAt ? ` · eliminated in generation ${n.eliminatedAt} (${n.eliminatedReason || 'eliminated'})` : ''}`;
          return (
            <g key={n.id} class={`node${n.eliminatedAt ? ' gone' : ''}${n.id === genomeId ? ' sel' : ''}`} transform={`translate(${p.x},${p.y})`}
              onMouseEnter={() => setHover(n.id)} onMouseLeave={() => setHover('')} onClick={() => selectGenome(n.id)}>
              <title>{tip}</title>
              <circle r={p.r} fill={n.eliminatedAt ? '#555a66' : colorOf(palette, n.model)} />
            </g>
          );
        })}
      </svg>
      {hovered?.bred && <Bred n={hovered} />}
      {selected && <Genome n={selected} />}
    </div>
  );
}

function Bred({ n }: { n: LineageNode }) {
  const b = n.bred!;
  return (
    <div class="bred">
      <strong>{n.id}</strong> bred from {n.parents.join(' × ')}
      <div class="small">crossover: {Object.entries(b.crossover).map(([t, p]) => `${t}←${p}`).join(', ') || '—'}</div>
      <div class="small">mutations: {b.mutations.map((m) => `${m.trait}: ${JSON.stringify(m.from)} → ${JSON.stringify(m.to)}`).join('; ') || '—'}</div>
      {b.changeNote && <div class="small">note: {b.changeNote}</div>}
    </div>
  );
}

function Genome({ n }: { n: LineageNode }) {
  const [msg, setMsg] = useState('');
  const exportAs = async (format: string) => {
    setMsg('');
    try {
      await download(`/api/genomes/${encodeURIComponent(n.id)}/export?format=${format}`, `${n.id}.${format === 'yaml' ? 'yaml' : 'md'}`);
    } catch (e) {
      setMsg(e instanceof ApiError ? `${e.message} (${e.status})` : String(e));
    }
  };
  return (
    <div class="genome">
      <h3>{n.id} <ModelChip model={n.model} /></h3>
      <div class="small">born in generation {n.generationBorn} · agents: {n.agents.map((a) => <AgentLink key={a} id={a} />)}</div>
      <div class="small">fitness: {Object.entries(n.fitness).map(([g, f]) => `g${g} ${f}`).join(', ') || '—'}</div>
      <label class="export">Export{' '}
        <select value="" onChange={(e) => { const v = (e.target as HTMLSelectElement).value; if (v) void exportAs(v); }} aria-label="export format">
          <option value="">choose a format…</option>
          {FORMATS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
        </select>
      </label>
      {msg && <p class="error">{msg}</p>}
      {n.genome && n.genome.runtime !== 'builtin' && (
        <p class="small muted">Runtime {n.genome.runtime}: traits are given as prompt text only; hard limits apply only to builtin.</p>
      )}
      {n.genome && <pre class="genome-json">{JSON.stringify(n.genome, null, 2)}</pre>}
    </div>
  );
}
