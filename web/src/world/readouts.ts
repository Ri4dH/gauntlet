// Readouts derived from the state for the canvas: the generation summary
// card, the bank scoreboard and the cards pinned on the job board.
import type { State } from '../state/model';
import { agentMetrics } from '../state/views';
import type { BoardCard } from './office';

export interface Summary {
  generation: number;
  completion: number;
  costPerMerged: number;
  escapedPerMerged: number;
  eliminated: string[];
  prev: { completion: number; costPerMerged: number; escapedPerMerged: number } | null;
}

/** short formats a credit amount compactly (1.2k, 34k). */
export const short = (n: number): string =>
  Math.abs(n) >= 10_000 ? `${Math.round(n / 1000)}k` : Math.abs(n) >= 1000 ? `${(n / 1000).toFixed(1)}k` : `${Math.round(n)}`;

/** summarize is the card shown when a generation ends, with the change from the previous one. */
export function summarize(s: State, gen: number): Summary | null {
  const gs = s.generations;
  const i = gs.findIndex((g) => g.generation === gen);
  const g = gs[i];
  if (!g?.stats) return null;
  const p = i > 0 ? gs[i - 1]?.stats : null;
  return {
    generation: gen, completion: g.stats.completion, costPerMerged: g.stats.cost_per_merged_ticket,
    escapedPerMerged: g.stats.escaped_bugs_per_merged_ticket,
    eliminated: g.eliminated.map((id) => s.agents[id]?.name ?? id),
    prev: p ? { completion: p.completion, costPerMerged: p.cost_per_merged_ticket, escapedPerMerged: p.escaped_bugs_per_merged_ticket } : null,
  };
}

/** boardCards are the open tickets and the subcontracts not yet awarded. */
export function boardCards(s: State): BoardCard[] {
  const cards: BoardCard[] = s.ticketOrder.map((id) => s.tickets[id]).filter((t) => t && (t.state === 'open' || t.state === 'auctioning'))
    .map((t) => ({ id: t!.id, kind: t!.kind, sub: t!.kind === 'sub' }));
  for (const sub of Object.values(s.subs)) if (!sub.agentId && !sub.settled) cards.push({ id: sub.subTicketId, kind: 'sub', sub: true });
  return cards;
}

/** bankRows: the top five agents by profit this generation, and the
 * generation's cost per merged ticket (in credits). */
export function bankRows(s: State): { header: string; rows: string[] } {
  const rows = Object.values(s.agents).filter((a) => a.alive)
    .map((a) => ({ a, profit: agentMetrics(s, a.id, 'generation').profit }))
    .sort((x, y) => y.profit - x.profit).slice(0, 5)
    .map(({ a, profit }, i) => `${i + 1} ${a.name.slice(0, 14).padEnd(14)} ${profit >= 0 ? '+' : '−'}${short(Math.abs(profit))}`);
  const g = s.generations[s.generations.length - 1];
  let merged = 0, cost = 0;
  for (const a of Object.values(s.agents)) {
    const m = agentMetrics(s, a.id, 'generation');
    merged += m.tickets_merged;
    cost += m.cost_total;
  }
  const cpm = g?.stats ? g.stats.cost_per_merged_ticket : merged ? cost / merged : 0;
  return { header: `BANK g${s.season.generation} ${short(cpm)}c/merged`, rows };
}
