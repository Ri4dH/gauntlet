// The Leaderboard tab: a sortable table grouped by agent, model or lineage,
// over the current generation or the whole season.
import { useState } from 'preact/hooks';
import { leaderboard, pct, type Finished, type Group, type Scope } from '../state/views';
import { AgentLink, ModelChip, useCtx, useStoreTick } from './common';

type Col = keyof Pick<Finished, 'tickets_merged' | 'merge_rate' | 'escaped_per_merged' | 'bugs_caught' | 'cost_per_merged_usd' | 'tokens_total'
  | 'profit' | 'generations_survived'>;

const COLS: [Col, string, (m: Finished) => string][] = [
  ['tickets_merged', 'merged', (m) => String(m.tickets_merged)],
  ['merge_rate', 'merge rate', (m) => pct(m.merge_rate)],
  ['escaped_per_merged', 'escaped / merged', (m) => m.escaped_per_merged.toFixed(2)],
  ['bugs_caught', 'bugs caught', (m) => String(m.bugs_caught)],
  ['cost_per_merged_usd', 'cost / merged ($)', (m) => `$${m.cost_per_merged_usd.toFixed(4)}`],
  ['tokens_total', 'tokens', (m) => m.tokens_total.toLocaleString('en-US')],
  ['profit', 'profit', (m) => m.profit.toLocaleString('en-US')],
  ['generations_survived', 'generations', (m) => String(m.generations_survived)],
];

export function LeaderboardTab() {
  const { store } = useCtx();
  useStoreTick(store, 300);
  const [group, setGroup] = useState<Group>('agent');
  const [scope, setScope] = useState<Scope>('generation');
  const [sort, setSort] = useState<{ col: Col; desc: boolean }>({ col: 'profit', desc: true });
  const rows = leaderboard(store.state, group, scope).sort((a, b) => {
    const d = a.metrics[sort.col] - b.metrics[sort.col];
    return (sort.desc ? -d : d) || a.key.localeCompare(b.key);
  });
  const toggle = (col: Col) => setSort(sort.col === col ? { col, desc: !sort.desc } : { col, desc: col !== 'cost_per_merged_usd' && col !== 'escaped_per_merged' });
  return (
    <div class="leaderboard">
      <div class="toolbar">
        <div class="seg" role="group" aria-label="group">
          {(['agent', 'model', 'lineage'] as Group[]).map((g) => <button key={g} class={group === g ? 'on' : ''} onClick={() => setGroup(g)}>{g}</button>)}
        </div>
        <div class="seg" role="group" aria-label="scope">
          {(['generation', 'season'] as Scope[]).map((s) => <button key={s} class={scope === s ? 'on' : ''} onClick={() => setScope(s)}>{s}</button>)}
        </div>
        <div class="seg" role="group" aria-label="quick sort">
          <button class={sort.col === 'profit' ? 'on' : ''} onClick={() => setSort({ col: 'profit', desc: true })}>by profit</button>
          <button class={sort.col === 'cost_per_merged_usd' && !sort.desc ? 'on' : ''}
            onClick={() => setSort({ col: 'cost_per_merged_usd', desc: false })}>by cost per merged</button>
        </div>
      </div>
      <table class="grid sortable">
        <thead>
          <tr>
            <th>#</th><th>{group}</th>
            {COLS.map(([c, label]) => (
              <th key={c} class="num" aria-sort={sort.col === c ? (sort.desc ? 'descending' : 'ascending') : 'none'}>
                <button onClick={() => toggle(c)}>{label}{sort.col === c ? (sort.desc ? ' ▾' : ' ▴') : ''}</button>
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={r.key}>
              <td>{i + 1}</td>
              <td>{group === 'agent' ? <AgentLink id={r.key} /> : group === 'model' ? <ModelChip model={r.key} /> :
                <span class="mono" title={r.key}>{r.label.slice(0, 18)}</span>}{group !== 'agent' && <span class="muted"> ×{r.agents}</span>}</td>
              {COLS.map(([c, , f]) => <td key={c} class="num">{f(r.metrics)}</td>)}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
