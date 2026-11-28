// The Agent tab: header, balance sparkline, traits, current work with the
// live diff, and every agent metric of docs/economy.md.
import { useEffect, useRef, useState } from 'preact/hooks';
import { getJSON, type DiffResponse } from '../net/api';
import { creditsToUSD } from '../state/events';
import type { Agent, Attempt } from '../state/model';
import { agentMetrics, credits, pct, traitChips, type Finished } from '../state/views';
import { AgentLink, fmtUSD, KV, ModelChip, Section, Sparkline, TicketLink, useCtx, useStoreTick } from './common';

const DIFF_EVERY_MS = 2000;

export function AgentTab() {
  const { store, agentId, selectGenome } = useCtx();
  useStoreTick(store);
  const s = store.state;
  const a = s.agents[agentId];
  if (!a) {
    return <p class="empty">Click an agent in the office (or in the leaderboard) to see it here.</p>;
  }
  const parents = a.parents.filter((p) => p !== a.genomeId);
  const parentAgents = (g: string) => Object.values(s.agents).filter((x) => x.genomeId === g);
  const status = a.alive ? a.state : `eliminated (${a.eliminatedReason || 'bankrupt'}, generation ${a.eliminatedGeneration})`;
  const at = s.attempts[a.currentAttempt];
  return (
    <div class="agent-tab">
      <h2>{a.name} {a.awaitingUser && <span class="badge warn">awaiting you</span>}</h2>
      <KV rows={[
        ['model', <ModelChip model={a.model} />],
        ['runtime', a.runtime],
        ['generation born', String(a.generationBorn)],
        ['genome', <a href="#" onClick={(e) => { e.preventDefault(); selectGenome(a.genomeId); }}>{a.genomeId}</a>],
        ['parents', parents.length ? parents.map((g) => {
          const ps = parentAgents(g);
          return <span key={g} class="parent">{ps.length ? ps.map((p) => <AgentLink key={p.id} id={p.id} />) :
            <a href="#" onClick={(e) => { e.preventDefault(); selectGenome(g); }}>{g}</a>}</span>;
        }) : 'seed genome'],
        ['status', <span class={`state ${a.state}`}>{status}</span>],
      ]} />
      <div class="balance">
        <div>
          <div class="label">balance</div>
          <div class={`big ${a.balance < 0 ? 'neg' : ''}`}>{credits(a.balance)}c <span class="muted">({fmtUSD(creditsToUSD(a.balance))})</span></div>
        </div>
        <Sparkline points={a.balanceHistory} />
      </div>
      <Section title="Traits">
        <div class="chips">{traitChips(a).map((t) => <span key={t} class="chip">{t}</span>)}</div>
        {a.runtime !== 'builtin' && (
          <p class="small muted">{a.runtime} runs its own agent loop: these traits reach it as prompt text only, and limits such as read caps are not enforced.</p>
        )}
        {a.genome.prompt_addendum ? (
          <details class="addendum"><summary>Prompt addendum</summary><pre>{a.genome.prompt_addendum}</pre></details>
        ) : <p class="muted">No prompt addendum.</p>}
      </Section>
      <Section title="Current work">{at ? <CurrentWork agent={a} at={at} /> : <p class="muted">Not working on anything.</p>}</Section>
      <Section title="Stats">
        <Stats a={a} />
      </Section>
    </div>
  );
}

function CurrentWork({ agent, at }: { agent: Agent; at: Attempt }) {
  const steps = [...at.steps].reverse();
  return (
    <div>
      <KV rows={[
        ['ticket', <TicketLink id={at.ticketId} />],
        ['attempt', <span class="mono">{at.id}</span>],
        ['state', at.state],
        ['tokens', credits(at.tokens)],
        ['cost', `${credits(at.cost)}c (${fmtUSD(creditsToUSD(at.cost), 4)}) of ${credits(at.budgetCredits)}c budget`],
      ]} />
      <ol class="steps" reversed>
        {steps.slice(0, 50).map((st) => <li key={st.seq}><span class={`kind ${st.kind}`}>{st.kind}</span> {st.label}</li>)}
      </ol>
      <LiveDiff key={at.id} attempt={at} agent={agent} />
    </div>
  );
}

/** LiveDiff fetches the attempt's diff, again after each edit step, at most every 2 s. */
function LiveDiff({ attempt }: { attempt: Attempt; agent: Agent }) {
  const [diff, setDiff] = useState<DiffResponse | null>(null);
  const [err, setErr] = useState('');
  const last = useRef(0);
  const timer = useRef(0);
  const edits = attempt.steps.filter((s) => s.kind === 'edit' || s.kind === 'revise').length + attempt.submissions;
  useEffect(() => {
    const fetchDiff = () => {
      last.current = Date.now();
      getJSON<DiffResponse>(`/api/attempts/${encodeURIComponent(attempt.id)}/diff`)
        .then((d) => { setDiff(d); setErr(''); })
        .catch((e: unknown) => setErr(e instanceof Error ? e.message : String(e)));
    };
    const wait = Math.max(0, last.current + DIFF_EVERY_MS - Date.now());
    clearTimeout(timer.current);
    timer.current = window.setTimeout(fetchDiff, wait);
    return () => clearTimeout(timer.current);
  }, [attempt.id, edits]);
  return (
    <div class="diff">
      <div class="label">{diff?.live ? 'live diff (worktree)' : 'diff (last submission)'}</div>
      {err && <p class="error">diff unavailable: {err}</p>}
      <pre class="diff-body">{diff?.diff ? diff.diff.split('\n').map((l, i) => (
        <span key={i} class={l.startsWith('+') ? 'add' : l.startsWith('-') ? 'del' : l.startsWith('@@') ? 'hunk' : ''}>{l}{'\n'}</span>
      )) : <span class="muted">{diff ? 'no changes yet' : 'loading…'}</span>}</pre>
    </div>
  );
}

const METRIC_ROWS: [string, (m: Finished) => string][] = [
  ['tickets merged', (m) => String(m.tickets_merged)],
  ['attempts', (m) => String(m.attempts)],
  ['merge rate', (m) => pct(m.merge_rate)],
  ['escaped bugs', (m) => String(m.escaped_bugs)],
  ['escaped per merged', (m) => m.escaped_per_merged.toFixed(2)],
  ['bugs caught', (m) => String(m.bugs_caught)],
  ['tokens', (m) => credits(m.tokens_total)],
  ['cost', (m) => `${credits(m.cost_total)}c (${fmtUSD(m.cost_total_usd, 4)})`],
  ['cost per merged', (m) => `${credits(m.cost_per_merged)}c (${fmtUSD(m.cost_per_merged_usd, 4)})`],
  ['profit (fitness)', (m) => `${credits(m.profit)}c`],
  ['rounds survived', (m) => String(m.rounds_survived)],
  ['generations survived', (m) => String(m.generations_survived)],
  ['subcontracts given', (m) => String(m.subcontracts_given)],
  ['subcontracts taken', (m) => String(m.subcontracts_taken)],
  ['subcontract acceptance', (m) => pct(m.subcontract_acceptance_rate)],
];

function Stats({ a }: { a: Agent }) {
  const { store } = useCtx();
  const gen = agentMetrics(store.state, a.id, 'generation');
  const season = agentMetrics(store.state, a.id, 'season');
  return (
    <table class="grid">
      <thead><tr><th /><th>generation</th><th>season</th></tr></thead>
      <tbody>
        {METRIC_ROWS.map(([label, f]) => <tr key={label}><th>{label}</th><td>{f(gen)}</td><td>{f(season)}</td></tr>)}
      </tbody>
    </table>
  );
}
