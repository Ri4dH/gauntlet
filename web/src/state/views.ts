// Derived views: leaderboard rows (proj.Leaderboard), finished metrics and
// small formatting helpers shared by the canvas and the panels.
import { CREDITS_PER_USD } from './events';
import { emptyMetrics, type Agent, type Metrics, type State } from './model';

export interface Finished extends Metrics {
  merge_rate: number;
  escaped_per_merged: number;
  cost_per_merged: number;
  cost_per_merged_usd: number;
  cost_total_usd: number;
  subcontract_acceptance_rate: number;
}

export function addMetrics(m: Metrics, o: Metrics): void {
  for (const k of Object.keys(m) as (keyof Metrics)[]) m[k] += o[k];
}

export function finish(m: Metrics): Finished {
  const merged = Math.max(1, m.tickets_merged);
  const costPerMerged = m.cost_total / merged;
  return {
    ...m,
    merge_rate: m.attempts > 0 ? m.tickets_merged / m.attempts : 0,
    escaped_per_merged: m.escaped_bugs / merged,
    cost_per_merged: costPerMerged,
    cost_per_merged_usd: costPerMerged / CREDITS_PER_USD,
    cost_total_usd: m.cost_total / CREDITS_PER_USD,
    subcontract_acceptance_rate: m.subcontracts_taken > 0 ? m.subcontracts_accepted / m.subcontracts_taken : 0,
  };
}

/** agentMetrics sums an agent's metrics over the season or the current generation. */
export function agentMetrics(s: State, agentId: string, scope: 'season' | 'generation'): Finished {
  const m = emptyMetrics();
  for (const [g, gm] of Object.entries(s.agentGen[agentId] ?? {})) {
    if (scope === 'season' || Number(g) === s.season.generation) addMetrics(m, gm);
  }
  return finish(m);
}

export type Group = 'agent' | 'model' | 'lineage';
export type Scope = 'generation' | 'season';

export interface LeaderRow { key: string; label: string; agents: number; metrics: Finished }

export function leaderboard(s: State, group: Group, scope: Scope): LeaderRow[] {
  const rows = new Map<string, { key: string; label: string; agents: number; m: Metrics }>();
  for (const id of s.agentOrder) {
    const a = s.agents[id];
    if (!a) continue;
    const byGen = s.agentGen[a.id] ?? {};
    if (scope !== 'season' && byGen[s.season.generation] === undefined && !a.alive) continue;
    const m = emptyMetrics();
    for (const [g, gm] of Object.entries(byGen)) if (scope === 'season' || Number(g) === s.season.generation) addMetrics(m, gm);
    const key = group === 'model' ? a.model : group === 'lineage' ? a.lineage : a.id;
    const label = group === 'agent' ? a.name : key;
    let r = rows.get(key);
    if (!r) { r = { key, label, agents: 0, m: emptyMetrics() }; rows.set(key, r); }
    r.agents++;
    addMetrics(r.m, m);
  }
  return [...rows.values()]
    .map((r) => ({ key: r.key, label: r.label, agents: r.agents, metrics: finish(r.m) }))
    .sort((a, b) => b.metrics.profit - a.metrics.profit || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}

/** Families maps models to families; Colors maps families to CSS colors. */
export interface Palette { families: Record<string, string>; colors: Record<string, string> }

export const DEFAULT_COLORS: Record<string, string> = { anthropic: '#e07b39', openai: '#3fa45b', google: '#3b7dd8', other: '#8a8a8a' };

export function familyOf(p: Palette, model: string): string {
  return p.families[model] ?? 'other';
}

export function colorOf(p: Palette, model: string): string {
  const f = familyOf(p, model);
  return p.colors[f] ?? DEFAULT_COLORS[f] ?? DEFAULT_COLORS.other!;
}

export const usd = (credits: number, digits = 2): string => `$${(credits / CREDITS_PER_USD).toFixed(digits)}`;
export const credits = (c: number): string => Math.round(c).toLocaleString('en-US');
export const pct = (x: number): string => `${Math.round(x * 100)}%`;

/** traitChips lists an agent's traits in readable form. */
export function traitChips(a: Agent): string[] {
  const g = a.genome, t = g.traits, out: string[] = [];
  out.push(`planning: ${t.planning}`);
  if (t.test_first) out.push('test first');
  if (t.self_review) out.push('self review');
  if (t.context?.search_first) out.push('search first');
  if (t.run_tests_before_submit) out.push('runs tests');
  if (t.revise_on_review) out.push('revises on review');
  out.push(`max turns ${t.max_turns}`);
  out.push(`markup ×${g.bid_strategy.markup}`);
  out.push(`min confidence ${g.bid_strategy.min_confidence}`);
  if (g.subcontract_policy.enabled) out.push(`subcontracts ≤${pct(g.subcontract_policy.max_share)}`);
  return out;
}
