import { describe, expect, it } from 'vitest';
import type { GEvent, Payloads } from './events';
import { newState } from './model';
import { applyEvent } from './reducer';
import { SNAPSHOT_EVERY, Store } from './store';
import { leaderboard } from './views';

const genome = (model: string) => ({
  id: '', parents: [], generation_born: 1, runtime: 'builtin', model,
  traits: { planning: 'brief', test_first: false, self_review: false, context: { search_first: false, max_file_reads: 5, max_read_bytes: 1000 },
    max_turns: 10, run_tests_before_submit: false, revise_on_review: false },
  bid_strategy: { markup: 1.2, min_confidence: 0.5 }, subcontract_policy: { enabled: false, max_share: 0, prefer_cheaper_models: false },
  prompt_addendum: '',
});

/** Log builds envelopes with increasing sequence numbers. */
class Log {
  events: GEvent[] = [];
  add<K extends keyof Payloads>(gen: number, round: number, type: K, payload: Payloads[K]): void {
    const seq = this.events.length + 1;
    this.events.push({ seq, id: `e${seq}`, type, ts: new Date(1_700_000_000_000 + seq * 10).toISOString(), season_id: 's',
      generation: gen, round, actor: 'system', payload } as GEvent);
  }
}

// The same scenario as internal/proj/proj_test.go.
function scenario(): Log {
  const l = new Log();
  for (const id of ['a1', 'a2', 'a3']) {
    l.add(1, 0, 'AgentSpawned', { agent_id: id, name: id, slot: Number(id.slice(1)), genome_id: `g_${id}`, genome: genome('fake-good'), parent_genome_ids: [] });
  }
  l.add(1, 0, 'GenerationStarted', { generation: 1, base_commit: 'b', ticket_ids: ['T1'] });
  l.add(1, 0, 'TicketCreated', { ticket_id: 'T1', kind: 'feature', title: 't', difficulty: 4, bounty: 100, deps: [] });
  for (const id of ['a1', 'a2', 'a3']) l.add(1, 0, 'Transfer', { from: 'mint', to: `agent:${id}`, amount: 1000, reason: 'mint', ref: 'start' });
  l.add(1, 1, 'BidSubmitted', { ticket_id: 'T1', agent_id: 'a1', price: 50, confidence: 0.8, est_tokens: 10, rationale: '' });
  l.add(1, 1, 'BidSubmitted', { ticket_id: 'T1', agent_id: 'a2', price: 60, confidence: 0.7, est_tokens: 10, rationale: '' });
  l.add(1, 1, 'BidDeclined', { ticket_id: 'T1', agent_id: 'a3', reason: 'no_bid' });
  l.add(1, 1, 'AuctionResolved', { ticket_id: 'T1', winner_ids: ['a1', 'a2'], race: true, effective_prices: { a1: 50, a2: 60 } });
  l.add(1, 1, 'AttemptStarted', { attempt_id: 'x1', ticket_id: 'T1', agent_id: 'a1', runtime: 'builtin', budget_credits: 100, race_group: 'r' });
  l.add(1, 1, 'AttemptStarted', { attempt_id: 'x2', ticket_id: 'T1', agent_id: 'a2', runtime: 'builtin', budget_credits: 100, race_group: 'r' });
  l.add(1, 1, 'TokensMetered', { account: 'agent:a1', agent_id: 'a1', attempt_id: 'x1', purpose: 'attempt', model: 'fake-good', input_tokens: 100,
    output_tokens: 20, cache_read_tokens: 0, cache_write_tokens: 0, cost: 12 });
  l.add(1, 1, 'Transfer', { from: 'agent:a1', to: 'provider', amount: 12, reason: 'token_cost', ref: 'x1' });
  l.add(1, 1, 'ReviewAssigned', { attempt_id: 'x1', reviewer_id: 'a3' });
  l.add(1, 1, 'ReviewSubmitted', { attempt_id: 'x1', reviewer_id: 'a3', verdict: 'request_changes', comments_count: 0, claims_count: 1 });
  l.add(1, 1, 'BugClaimSubmitted', { claim_id: 'x1-c1', attempt_id: 'x1', reviewer_id: 'a3' });
  l.add(1, 1, 'BugClaimRejected', { claim_id: 'x1-c1', reason: 'passes on the attempt' });
  l.add(1, 1, 'AttemptCancelled', { attempt_id: 'x2', reason: 'race_lost' });
  l.add(1, 1, 'MergeSucceeded', { attempt_id: 'x1', ticket_id: 'T1', commit: 'c' });
  l.add(1, 1, 'TicketMerged', { ticket_id: 'T1', attempt_id: 'x1', commit: 'c' });
  l.add(1, 1, 'Transfer', { from: 'client', to: 'agent:a1', amount: 50, reason: 'payment', ref: 'x1' });
  l.add(1, 1, 'AgentBankrupt', { agent_id: 'a2', balance: -1 });
  l.add(1, 1, 'AgentEliminated', { agent_id: 'a2', reason: 'bankrupt', rank: 3, fitness: 0 });
  l.add(1, 1, 'RoundEnded', { round: 1 });
  return l;
}

describe('applyEvent', () => {
  it('follows agents, tickets and metrics like internal/proj', () => {
    const s = newState();
    for (const e of scenario().events) applyEvent(s, e);
    const a1 = s.agents.a1!, a2 = s.agents.a2!, a3 = s.agents.a3!;
    expect(a1.state).toBe('idle');
    expect(a1.currentAttempt).toBe('');
    expect(a1.balance).toBe(1000 - 12 + 50);
    expect(a2.alive).toBe(false);
    expect(a2.state).toBe('eliminated');
    expect(a3.state).toBe('idle');
    const t = s.tickets.T1!;
    expect(t.state).toBe('merged');
    expect(t.attempts).toEqual(['x1', 'x2']);
    expect(t.bids.filter((b) => b.won).map((b) => b.agentId)).toEqual(['a1', 'a2']);
    expect(s.attempts.x1!.review!.claims[0]!.status).toBe('rejected');
    expect(s.attempts.x1!.tokens).toBe(120);
    const m1 = s.agentGen.a1![1]!;
    expect(m1).toMatchObject({ tickets_merged: 1, attempts: 1, rounds_survived: 1, cost_total: 12, tokens_total: 120, profit: 50 - 12 });
    expect(s.agentGen.a2![1]!.attempts).toBe(0); // race lost
    const rows = leaderboard(s, 'model', 'season');
    expect(rows).toHaveLength(1);
    expect(rows[0]!.agents).toBe(3);
    expect(rows[0]!.metrics.tickets_merged).toBe(1);
    // A new generation resets the board but keeps agents and attempts.
    applyEvent(s, { seq: 99, id: 'x', type: 'GenerationStarted', ts: '', season_id: 's', generation: 2, round: 0, actor: 'system',
      payload: { generation: 2, base_commit: 'b', ticket_ids: [] } });
    expect(Object.keys(s.tickets)).toHaveLength(0);
    expect(Object.keys(s.agents)).toHaveLength(3);
    expect(s.attempts.x1).toBeDefined();
  });
});

describe('Store', () => {
  const longLog = (): GEvent[] => {
    const l = scenario();
    for (let i = 0; i < SNAPSHOT_EVERY * 3; i++) {
      l.add(1, 1, 'Transfer', { from: 'agent:a1', to: 'agent:a3', amount: 1 + (i % 7), reason: 'review_fee', ref: `r${i}` });
    }
    return l.events;
  };

  it('seeks to the same state as folding from the start', () => {
    const evs = longLog();
    const st = new Store();
    st.mode = 'replay';
    for (const e of evs) st.ingest(e);
    st.seek(evs.length);
    const full = JSON.stringify(st.state);
    for (const target of [7, SNAPSHOT_EVERY + 3, 2 * SNAPSHOT_EVERY, 120, evs.length - 1, 0, evs.length]) {
      st.seek(target);
      const fresh = newState();
      for (const e of evs.slice(0, target)) applyEvent(fresh, e);
      expect(JSON.stringify(st.state)).toBe(JSON.stringify(fresh));
    }
    expect(JSON.stringify(st.state)).toBe(full);
  });

  it('plays a replay on its clock and ignores duplicates', () => {
    const evs = scenario().events;
    const st = new Store();
    st.mode = 'replay';
    st.speed = 1;
    for (const e of evs) st.ingest(e);
    st.ingest(evs[3]!);
    expect(st.log).toHaveLength(evs.length);
    const batches: number[] = [];
    st.subscribe((b) => batches.push(b.events.length));
    st.tick(25); // 10 ms between events
    expect(st.cursor).toBeGreaterThan(1);
    expect(st.cursor).toBeLessThan(evs.length);
    st.tick(10_000);
    expect(st.cursor).toBe(evs.length);
    expect(batches.reduce((a, b) => a + b, 0)).toBe(evs.length);
  });

  it('folds the live backlog silently, then streams', () => {
    const evs = scenario().events;
    const st = new Store();
    st.catchUpTo = 10;
    const seen: { n: number; reset: boolean }[] = [];
    st.subscribe((b) => seen.push({ n: b.events.length, reset: b.reset }));
    for (const e of evs.slice(0, 10)) st.ingest(e);
    st.tick(16);
    expect(seen).toEqual([{ n: 0, reset: true }]);
    for (const e of evs.slice(10)) st.ingest(e);
    st.tick(16);
    expect(seen[1]).toEqual({ n: evs.length - 10, reset: false });
  });
});
