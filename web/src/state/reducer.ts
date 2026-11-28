// applyEvent folds one event into the state: a port of internal/proj
// (apply.go, apply_work.go), the lineage projection of internal/evolution
// and the fitness projection of internal/market, so that the browser shows
// the same numbers as the API at every point of a replay.
import type { GEvent, Payloads } from './events';
import { emptyMetrics, type Agent, type AgentState, type Attempt, type Metrics, type State, type Ticket, type TicketState } from './model';

const agentOf = (account: string): string => (account.startsWith('agent:') ? account.slice(6) : '');

function metrics(s: State, agentId: string, gen: number): Metrics {
  const byGen = (s.agentGen[agentId] ??= {});
  return (byGen[gen] ??= emptyMetrics());
}

function setAgent(s: State, id: string, state: AgentState): void {
  const a = s.agents[id];
  if (a && a.alive) a.state = state;
}

function setTicket(t: Ticket | undefined, state: TicketState): void {
  if (t && t.state !== 'merged') t.state = state;
}

const ticketOf = (s: State, attemptId: string): Ticket | undefined => {
  const a = s.attempts[attemptId];
  return a ? s.tickets[a.ticketId] : undefined;
};

function lineageNode(s: State, id: string) {
  return (s.lineage[id] ??= { id, model: '', generationBorn: 0, parents: [], fitness: {}, eliminatedAt: 0, eliminatedReason: '',
    agents: [], genome: null, bred: null });
}

/** lineageRoot follows first parents to the seed genome (evolution.Lineage.Root). */
export function lineageRoot(s: State, genomeId: string): string {
  const seen = new Set<string>();
  let id = genomeId;
  while (!seen.has(id)) {
    seen.add(id);
    const n = s.lineage[id];
    const p = n?.parents[0];
    if (!n || p === undefined || p === id) return id;
    id = p;
  }
  return id;
}

function applyFitness(s: State, gen: number, t: Payloads['Transfer']): void {
  const f = (s.fitness[gen] ??= {});
  const owner = (s.escrowOwner[gen] ??= {});
  const from = agentOf(t.from), to = agentOf(t.to);
  const add = (id: string, v: number) => { f[id] = (f[id] ?? 0) + v; };
  switch (t.reason) {
    case 'payment': case 'review_fee': case 'bug_bounty': case 'subcontract_payment': case 'fix_bounty_funding':
      if (to) add(to, t.amount);
      break;
    case 'deposit_lock': case 'subcontract_escrow':
      if (from) owner[t.to] = from;
      if (t.reason === 'subcontract_escrow' && from) add(from, -t.amount);
      break;
    case 'subcontract_refund':
      if (to) add(to, t.amount);
      break;
    case 'deposit_forfeit': {
      const o = owner[t.from];
      if (o) add(o, -t.amount);
      if (to) add(to, t.amount);
      break;
    }
    case 'token_cost': case 'rent': case 'clawback': case 'claim_fee':
      if (from) add(from, -t.amount);
      break;
  }
}

function applyTransfer(s: State, e: GEvent, t: Payloads['Transfer']): void {
  s.balances[t.from] = (s.balances[t.from] ?? 0) - t.amount;
  s.balances[t.to] = (s.balances[t.to] ?? 0) + t.amount;
  applyFitness(s, e.generation, t);
  for (const acc of [t.from, t.to]) {
    const id = agentOf(acc);
    if (!id) continue;
    const a = s.agents[id];
    if (a) {
      a.balance = s.balances[acc] ?? 0;
      a.balanceHistory.push([e.seq, a.balance]);
    }
    metrics(s, id, e.generation).profit = s.fitness[e.generation]?.[id] ?? 0;
  }
}

function attemptDone(s: State, attemptId: string): void {
  const at = s.attempts[attemptId];
  if (!at) return;
  const a = s.agents[at.agentId];
  if (a && a.currentAttempt === attemptId) {
    a.currentAttempt = '';
    a.awaitingUser = false;
    setAgent(s, a.id, 'idle');
  }
}

function resolveClaim(s: State, claimId: string, status: 'verified' | 'rejected', reason: string): void {
  const a = s.attempts[s.claims[claimId]?.attemptId ?? ''];
  for (const c of a?.review?.claims ?? []) {
    if (c.id === claimId) { c.status = status; c.reason = reason; }
  }
}

function newAttempt(e: GEvent, v: Payloads['AttemptStarted']): Attempt {
  return {
    id: v.attempt_id, ticketId: v.ticket_id, agentId: v.agent_id, runtime: v.runtime, raceGroup: v.race_group ?? '',
    generation: e.generation, round: e.round, budgetCredits: v.budget_credits, isSub: v.ticket_id.startsWith('SUB-'),
    state: 'working', failReason: '', cancelReason: '', steps: [], submissions: 0, summary: '', filesChanged: 0,
    linesAdded: 0, linesRemoved: 0, baseCommit: v.base_commit ?? '', headCommit: '', mergeCommit: '', gates: [],
    violations: [], conflicts: [], review: null, subcontracts: [], tokens: 0, cost: 0, userDecision: '',
  };
}

function spawn(s: State, e: GEvent & { type: 'AgentSpawned' }): void {
  const v = e.payload;
  const n = lineageNode(s, v.genome_id);
  n.model = v.genome.model;
  n.generationBorn = v.genome.generation_born;
  n.genome = v.genome;
  if (n.parents.length === 0) n.parents = [...(v.parent_genome_ids ?? [])];
  n.agents.push(v.agent_id);
  s.agentGenome[v.agent_id] = v.genome_id;
  const a: Agent = {
    id: v.agent_id, name: v.name, slot: v.slot, genomeId: v.genome_id, genome: v.genome, parents: [...(v.parent_genome_ids ?? [])],
    model: v.genome.model, runtime: v.genome.runtime, generationBorn: v.genome.generation_born, lineage: lineageRoot(s, v.genome_id),
    alive: true, state: 'idle', eliminatedReason: '', eliminatedGeneration: 0, balance: s.balances[`agent:${v.agent_id}`] ?? 0,
    currentAttempt: '', balanceHistory: [], awaitingUser: false,
  };
  if (!s.agents[a.id]) s.agentOrder.push(a.id);
  s.agents[a.id] = a;
}

/** applyEvent folds e into s (in place) and returns s. */
export function applyEvent(s: State, e: GEvent): State {
  if (e.seq > s.season.lastSeq) s.season.lastSeq = e.seq;
  if (e.generation > 0 && e.generation >= s.season.generation) s.season.generation = e.generation;
  switch (e.type) {
    case 'SeasonStarted': {
      const v = e.payload;
      Object.assign(s.season, { id: v.season_id, mode: v.mode, seed: v.seed, control: v.control, configHash: v.config_hash, started: true });
      break;
    }
    case 'SeasonEnded':
      s.season.ended = true;
      s.season.endReason = e.payload.reason;
      break;
    case 'GenerationStarted':
      s.season.generation = e.payload.generation;
      s.season.round = 0;
      s.tickets = {};
      s.ticketOrder = [];
      s.generations.push({ generation: e.payload.generation, baseCommit: e.payload.base_commit, rounds: 0, ended: false, stats: null, eliminated: [] });
      for (const a of Object.values(s.agents)) a.balanceHistory = [[e.seq, a.balance]];
      break;
    case 'GenerationEnded': {
      const g = s.generations.find((x) => x.generation === e.payload.generation);
      if (g) { g.ended = true; g.stats = e.payload.stats; }
      for (const a of Object.values(s.agents)) {
        if (a.alive) metrics(s, a.id, e.payload.generation).generations_survived++;
        if (a.state === 'bidding') a.state = 'idle'; // bids of the last round that never reached an auction
      }
      s.bidding = {};
      for (const [agent, f] of Object.entries(e.payload.stats.agent_fitness ?? {})) {
        const n = s.lineage[s.agentGenome[agent] ?? ''];
        if (n) n.fitness[e.payload.generation] = (n.fitness[e.payload.generation] ?? 0) + f;
      }
      break;
    }
    case 'RoundStarted': {
      s.season.round = e.payload.round;
      const g = s.generations.find((x) => x.generation === e.generation);
      if (g) g.rounds = e.payload.round;
      break;
    }
    case 'RoundEnded':
      for (const a of Object.values(s.agents)) if (a.alive) metrics(s, a.id, e.generation).rounds_survived++;
      break;
    case 'Transfer':
      applyTransfer(s, e, e.payload);
      break;
    case 'TokensMetered': {
      const v = e.payload;
      const tokens = v.input_tokens + v.output_tokens + v.cache_read_tokens + v.cache_write_tokens;
      s.season.spendCredits += v.cost;
      if (v.agent_id && v.account.startsWith('agent:')) {
        const m = metrics(s, v.agent_id, e.generation);
        m.cost_total += v.cost;
        m.tokens_total += tokens;
      }
      const at = s.attempts[v.attempt_id ?? ''];
      if (at) { at.cost += v.cost; at.tokens += tokens; }
      break;
    }
    default:
      applyAgents(s, e);
      applyTickets(s, e);
      applyAttempts(s, e);
      applyWorkspace(s, e);
  }
  return s;
}

function applyAgents(s: State, e: GEvent): void {
  switch (e.type) {
    case 'AgentSpawned':
      spawn(s, e);
      break;
    case 'GenomeBred': {
      const n = lineageNode(s, e.payload.genome_id);
      n.parents = [...e.payload.parent_genome_ids];
      n.bred = { crossover: e.payload.crossover ?? {}, mutations: e.payload.mutations ?? [], changeNote: e.payload.change_note };
      break;
    }
    case 'AgentBankrupt':
      setAgent(s, e.payload.agent_id, 'eliminated');
      break;
    case 'AgentEliminated': {
      const a = s.agents[e.payload.agent_id];
      if (a) {
        a.alive = false; a.state = 'eliminated'; a.currentAttempt = '';
        a.eliminatedReason = e.payload.reason; a.eliminatedGeneration = e.generation;
      }
      const n = s.lineage[s.agentGenome[e.payload.agent_id] ?? ''];
      if (n && n.eliminatedAt === 0) { n.eliminatedAt = s.season.generation; n.eliminatedReason = e.payload.reason; }
      s.generations.find((g) => g.generation === e.generation)?.eliminated.push(e.payload.agent_id);
      break;
    }
    case 'BidSubmitted': case 'BidDeclined':
      setAgent(s, e.payload.agent_id, 'bidding');
      s.bidding[e.payload.agent_id] = true;
      break;
    case 'AuctionResolved':
      for (const id of Object.keys(s.bidding)) {
        const a = s.agents[id];
        if (a && a.state === 'bidding') a.state = 'idle';
      }
      s.bidding = {};
      break;
    case 'AttemptStarted': {
      const v = e.payload;
      setAgent(s, v.agent_id, v.ticket_id.startsWith('SUB-') ? 'subcontracting' : 'working');
      const a = s.agents[v.agent_id];
      if (a) a.currentAttempt = v.attempt_id;
      break;
    }
    case 'ReviewAssigned':
      setAgent(s, e.payload.reviewer_id, 'reviewing');
      break;
    case 'ReviewSubmitted':
      if (e.payload.reviewer_id) setAgent(s, e.payload.reviewer_id, 'idle');
      break;
    case 'AttemptFailed': case 'AttemptCancelled': case 'MergeSucceeded':
      attemptDone(s, e.payload.attempt_id);
      break;
    case 'SubcontractSettled': {
      const sub = s.subs[e.payload.sub_id];
      const a = sub?.agentId ? s.agents[sub.agentId] : undefined;
      if (a && a.currentAttempt === e.payload.sub_id) { a.currentAttempt = ''; setAgent(s, a.id, 'idle'); }
      break;
    }
    case 'BugClaimSubmitted':
      s.claims[e.payload.claim_id] = { attemptId: e.payload.attempt_id, reviewerId: e.payload.reviewer_id };
      break;
    case 'BugClaimVerified': {
      const r = s.claims[e.payload.claim_id]?.reviewerId;
      if (r) metrics(s, r, e.generation).bugs_caught++;
      break;
    }
    case 'EscapedBugDetected':
      s.bugs[e.payload.bug_id] = { tests: [...e.payload.tests], agentId: '', attemptId: '' };
      break;
    case 'BugAttributed': {
      metrics(s, e.payload.agent_id, e.generation).escaped_bugs++;
      const b = (s.bugs[e.payload.bug_id] ??= { tests: [], agentId: '', attemptId: '' });
      b.agentId = e.payload.agent_id;
      b.attemptId = e.payload.attempt_id;
      break;
    }
  }
}

function applyTickets(s: State, e: GEvent): void {
  switch (e.type) {
    case 'TicketCreated': {
      const v = e.payload;
      if (!s.tickets[v.ticket_id]) s.ticketOrder.push(v.ticket_id);
      s.tickets[v.ticket_id] = {
        id: v.ticket_id, kind: v.kind, title: v.title, description: v.description ?? '', acceptanceCriteria: [...(v.acceptance_criteria ?? [])],
        difficulty: v.difficulty, bounty: v.bounty, deps: [...(v.deps ?? [])], state: 'created', reopened: 0, escalations: 0, assignees: [],
        bids: [], attempts: [], mergedAttempt: '', mergeCommit: '', sourceBugId: v.source_bug_id ?? '', parentAttemptId: v.parent_attempt_id ?? '',
        generation: e.generation,
      };
      break;
    }
    case 'TicketOpened':
      setTicket(s.tickets[e.payload.ticket_id], 'open');
      break;
    case 'TicketReopened': {
      const t = s.tickets[e.payload.ticket_id];
      if (t) { setTicket(t, 'open'); t.reopened++; t.assignees = []; }
      break;
    }
    case 'TicketUnassignable':
      setTicket(s.tickets[e.payload.ticket_id], 'unassignable');
      break;
    case 'BountyEscalated': {
      const t = s.tickets[e.payload.ticket_id];
      if (t) { t.bounty = e.payload.bounty; t.escalations = e.payload.escalation; }
      break;
    }
    case 'BidSubmitted': {
      const v = e.payload, t = s.tickets[v.ticket_id];
      if (t) {
        setTicket(t, 'auctioning');
        t.bids.push({ agentId: v.agent_id, round: e.round, price: v.price, confidence: v.confidence, estTokens: v.est_tokens,
          rationale: v.rationale, declined: '', effective: 0, won: false });
      }
      break;
    }
    case 'BidDeclined': {
      const t = s.tickets[e.payload.ticket_id];
      t?.bids.push({ agentId: e.payload.agent_id, round: e.round, price: 0, confidence: 0, estTokens: 0, rationale: '',
        declined: e.payload.reason, effective: 0, won: false });
      break;
    }
    case 'AuctionResolved': {
      const v = e.payload, t = s.tickets[v.ticket_id];
      if (!t) break;
      setTicket(t, 'assigned');
      t.assignees = [...v.winner_ids];
      for (const b of t.bids) {
        if (b.round !== e.round) continue;
        b.effective = v.effective_prices?.[b.agentId] ?? 0;
        b.won = v.winner_ids.includes(b.agentId) && b.declined === '';
      }
      break;
    }
    case 'TicketMerged': {
      const t = s.tickets[e.payload.ticket_id];
      if (t) { t.state = 'merged'; t.mergedAttempt = e.payload.attempt_id; t.mergeCommit = e.payload.commit; }
      break;
    }
    case 'AttemptStarted': {
      const t = s.tickets[e.payload.ticket_id];
      if (t) { setTicket(t, 'in_progress'); t.attempts.push(e.payload.attempt_id); }
      break;
    }
    case 'AttemptSubmitted':
      setTicket(ticketOf(s, e.payload.attempt_id), 'submitted');
      break;
    case 'GateRun':
      setTicket(ticketOf(s, e.payload.attempt_id), 'gating');
      break;
    case 'ReviewAssigned':
      setTicket(ticketOf(s, e.payload.attempt_id), 'in_review');
      break;
    case 'ReviewSubmitted':
      setTicket(ticketOf(s, e.payload.attempt_id), s.season.mode === 'workspace' ? 'awaiting_user' : 'queued');
      break;
  }
}

function applyAttempts(s: State, e: GEvent): void {
  switch (e.type) {
    case 'AttemptStarted': {
      const at = newAttempt(e, e.payload);
      s.attempts[at.id] = at;
      if (!at.isSub) metrics(s, at.agentId, e.generation).attempts++;
      break;
    }
    case 'AttemptProgress':
      s.attempts[e.payload.attempt_id]?.steps.push({ step: e.payload.step, kind: e.payload.kind, label: e.payload.label, seq: e.seq });
      break;
    case 'AttemptSubmitted': {
      const v = e.payload, a = s.attempts[v.attempt_id];
      if (!a) break;
      a.state = 'submitted'; a.summary = v.summary; a.submissions++;
      a.filesChanged = v.files_changed; a.linesAdded = v.lines_added; a.linesRemoved = v.lines_removed;
      if (v.base_commit) a.baseCommit = v.base_commit;
      a.headCommit = v.head_commit ?? '';
      break;
    }
    case 'StaticCheckFailed': {
      const a = s.attempts[e.payload.attempt_id];
      if (a) a.violations = [...e.payload.violations];
      break;
    }
    case 'GateRun': {
      const v = e.payload, a = s.attempts[v.attempt_id];
      if (a) { a.state = 'gating'; a.gates.push({ passed: v.passed, visible: v.visible, hidden: v.hidden, retry: v.retry }); }
      break;
    }
    case 'ReviewAssigned': {
      const a = s.attempts[e.payload.attempt_id];
      if (a) { a.state = 'in_review'; a.review = { reviewerId: e.payload.reviewer_id, verdict: '', commentsCount: 0, claimsCount: 0, claims: [] }; }
      break;
    }
    case 'ReviewSubmitted': {
      const v = e.payload, a = s.attempts[v.attempt_id];
      if (!a) break;
      a.state = s.season.mode === 'workspace' ? 'awaiting_user' : 'queued';
      a.review ??= { reviewerId: '', verdict: '', commentsCount: 0, claimsCount: 0, claims: [] };
      Object.assign(a.review, { reviewerId: v.reviewer_id, verdict: v.verdict, commentsCount: v.comments_count, claimsCount: v.claims_count });
      if (a.state === 'awaiting_user') {
        const ag = s.agents[a.agentId];
        if (ag) ag.awaitingUser = true;
      }
      break;
    }
    case 'BugClaimSubmitted':
      s.attempts[e.payload.attempt_id]?.review?.claims.push({ id: e.payload.claim_id, reviewerId: e.payload.reviewer_id, status: 'submitted', reason: '' });
      break;
    case 'BugClaimVerified':
      resolveClaim(s, e.payload.claim_id, 'verified', e.payload.reason);
      break;
    case 'BugClaimRejected':
      resolveClaim(s, e.payload.claim_id, 'rejected', e.payload.reason);
      break;
    case 'MergeConflict': {
      const a = s.attempts[e.payload.attempt_id];
      if (a) a.conflicts = [...e.payload.files];
      break;
    }
    case 'MergeSucceeded': {
      const a = s.attempts[e.payload.attempt_id];
      if (a) { a.state = 'merged'; a.mergeCommit = e.payload.commit; metrics(s, a.agentId, e.generation).tickets_merged++; }
      break;
    }
    case 'AttemptFailed': {
      const a = s.attempts[e.payload.attempt_id];
      if (a) { a.state = 'failed'; a.failReason = e.payload.reason; }
      break;
    }
    case 'AttemptCancelled': {
      const a = s.attempts[e.payload.attempt_id];
      if (!a) break;
      a.state = 'cancelled';
      a.cancelReason = e.payload.reason;
      if (e.payload.reason === 'race_lost' && !a.isSub) metrics(s, a.agentId, a.generation).attempts--;
      break;
    }
    case 'SubcontractPosted': {
      const v = e.payload;
      s.subs[v.sub_id] = { id: v.sub_id, contractorAttemptId: v.contractor_attempt_id, subTicketId: v.sub_ticket_id, maxPrice: v.max_price,
        agentId: '', price: 0, settled: false, accepted: false, reason: '' };
      const a = s.attempts[v.contractor_attempt_id];
      if (a) { a.subcontracts.push(v.sub_id); metrics(s, a.agentId, e.generation).subcontracts_given++; }
      break;
    }
    case 'SubcontractAwarded': {
      const sub = s.subs[e.payload.sub_id];
      if (sub) { sub.agentId = e.payload.agent_id; sub.price = e.payload.price; }
      metrics(s, e.payload.agent_id, e.generation).subcontracts_taken++;
      break;
    }
    case 'SubcontractSettled': {
      const sub = s.subs[e.payload.sub_id];
      if (!sub) break;
      sub.settled = true; sub.accepted = e.payload.accepted; sub.reason = e.payload.reason;
      if (e.payload.accepted && sub.agentId) metrics(s, sub.agentId, e.generation).subcontracts_accepted++;
      break;
    }
  }
}

function applyWorkspace(s: State, e: GEvent): void {
  switch (e.type) {
    case 'UserRequestReceived':
      if (!s.requests[e.payload.request_id]) s.requestOrder.push(e.payload.request_id);
      s.requests[e.payload.request_id] = { id: e.payload.request_id, text: e.payload.text, draft: null, confirmed: false };
      break;
    case 'TicketDraftProposed': {
      const r = (s.requests[e.payload.request_id] ??= { id: e.payload.request_id, text: '', draft: null, confirmed: false });
      r.draft = e.payload.draft;
      break;
    }
    case 'UserDecision': {
      const a = s.attempts[e.payload.attempt_id];
      if (!a) break;
      a.userDecision = e.payload.decision;
      if (e.payload.decision === 'accept') a.state = 'queued';
      const ag = s.agents[a.agentId];
      if (ag) ag.awaitingUser = false;
      setTicket(s.tickets[a.ticketId], 'queued');
      break;
    }
  }
}
