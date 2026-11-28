// The event envelope and payloads, mirroring internal/events (the canonical
// names of docs/architecture.md, "Event catalogue").

export interface Envelope {
  seq: number;
  id: string;
  type: string;
  ts: string;
  season_id: string;
  generation: number;
  round: number;
  actor: string;
  payload: unknown;
}

export interface TestCounts { passed: number; failed: number }
export interface Violation { rule: string; path: string; detail: string }

export interface GenerationStats {
  completion: number;
  tickets_merged: number;
  cost_per_merged_ticket: number;
  escaped_bugs_per_merged_ticket: number;
  total_cost_usd: number;
  heldout_pass_rate: number;
  heldout_cost_per_pass: number;
  population_composition: Record<string, number>;
  system_cost_usd: number;
  agent_balances?: Record<string, number>;
  agent_fitness?: Record<string, number>;
}

export interface Genome {
  id: string;
  parents: string[];
  generation_born: number;
  runtime: string;
  model: string;
  traits: {
    planning: string;
    test_first: boolean;
    self_review: boolean;
    context: { search_first: boolean; max_file_reads: number; max_read_bytes: number };
    max_turns: number;
    run_tests_before_submit: boolean;
    revise_on_review: boolean;
  };
  bid_strategy: { markup: number; min_confidence: number };
  subcontract_policy: { enabled: boolean; max_share: number; prefer_cheaper_models: boolean };
  prompt_addendum: string;
}

export interface Mutation { trait: string; from: unknown; to: unknown }
export interface Draft { title: string; description: string; acceptance_criteria: string[]; difficulty: number; bounty: number }

/** Payloads maps each event type to its payload. */
export interface Payloads {
  SeasonStarted: { season_id: string; mode: string; seed: number; control: string; config_hash: string };
  SeasonEnded: { reason: string };
  GenerationStarted: { generation: number; base_commit: string; ticket_ids: string[] };
  GenerationEnded: { generation: number; stats: GenerationStats };
  RoundStarted: { round: number };
  RoundEnded: { round: number };
  AgentSpawned: { agent_id: string; name: string; slot: number; genome_id: string; genome: Genome; parent_genome_ids: string[] };
  GenomeBred: { genome_id: string; parent_genome_ids: string[]; crossover: Record<string, string>; mutations: Mutation[]; change_note: string };
  AgentBankrupt: { agent_id: string; balance: number };
  AgentEliminated: { agent_id: string; reason: string; rank: number; fitness: number };
  TicketCreated: {
    ticket_id: string; kind: string; title: string; difficulty: number; bounty: number; deps: string[];
    parent_attempt_id?: string; source_bug_id?: string; description?: string; acceptance_criteria?: string[];
  };
  TicketOpened: { ticket_id: string };
  BountyEscalated: { ticket_id: string; bounty: number; escalation: number };
  TicketUnassignable: { ticket_id: string };
  TicketReopened: { ticket_id: string; reason: string };
  TicketMerged: { ticket_id: string; attempt_id: string; commit: string };
  BidSubmitted: { ticket_id: string; agent_id: string; price: number; confidence: number; est_tokens: number; rationale: string };
  BidDeclined: { ticket_id: string; agent_id: string; reason: string };
  AuctionResolved: { ticket_id: string; winner_ids: string[]; race: boolean; effective_prices: Record<string, number> };
  Transfer: { from: string; to: string; amount: number; reason: string; ref: string };
  AttemptStarted: { attempt_id: string; ticket_id: string; agent_id: string; runtime: string; budget_credits: number; race_group?: string; base_commit?: string };
  AttemptProgress: { attempt_id: string; step: number; kind: string; label: string };
  AttemptSubmitted: { attempt_id: string; summary: string; files_changed: number; lines_added: number; lines_removed: number; base_commit?: string; head_commit?: string };
  AttemptFailed: { attempt_id: string; reason: string };
  AttemptCancelled: { attempt_id: string; reason: string };
  TokensMetered: {
    account: string; agent_id?: string; attempt_id?: string; purpose: string; model: string; input_tokens: number;
    output_tokens: number; cache_read_tokens: number; cache_write_tokens: number; cost: number; estimated?: boolean;
  };
  BudgetRefused: { scope: string; agent_id?: string; attempt_id?: string; needed: number; remaining: number };
  StaticCheckFailed: { attempt_id: string; violations: Violation[] };
  GateRun: { attempt_id: string; passed: boolean; visible: TestCounts; hidden: TestCounts; retry: number; duration_ms: number };
  ReviewAssigned: { attempt_id: string; reviewer_id: string };
  ReviewSubmitted: { attempt_id: string; reviewer_id: string; verdict: string; comments_count: number; claims_count: number };
  BugClaimSubmitted: { claim_id: string; attempt_id: string; reviewer_id: string };
  BugClaimVerified: { claim_id: string; reason: string };
  BugClaimRejected: { claim_id: string; reason: string };
  MergeConflict: { attempt_id: string; files: string[] };
  MergeSucceeded: { attempt_id: string; ticket_id: string; commit: string };
  RegressionRun: { commit: string; passed: number; failed: number; newly_failing: string[] };
  FlakyTestDetected: { test_id: string; commit: string };
  EscapedBugDetected: { bug_id: string; tests: string[]; good_commit: string; bad_commit: string };
  BugAttributed: { bug_id: string; attempt_id: string; agent_id: string; commit: string; method: string };
  SubcontractPosted: { sub_id: string; contractor_attempt_id: string; sub_ticket_id: string; max_price: number };
  SubcontractAwarded: { sub_id: string; agent_id: string; price: number };
  SubcontractSettled: { sub_id: string; accepted: boolean; reason: string };
  HeldoutResult: { genome_id: string; agent_id: string; ticket_id: string; passed: boolean; cost: number };
  UserRequestReceived: { request_id: string; text: string };
  TicketDraftProposed: { request_id: string; draft: Draft };
  UserDecision: { attempt_id: string; decision: string; reason: string };
  UserBugReport: { ticket_id: string; text: string };
}

export type EventType = keyof Payloads;

/** GEvent is an envelope whose payload is typed by its type. */
export type GEvent = { [K in EventType]: Omit<Envelope, 'type' | 'payload'> & { type: K; payload: Payloads[K] } }[EventType];

/** parseEvent validates the envelope of a message from /ws/events. Events of
 * types this UI does not know are kept (the reducer skips them) so that
 * sequence numbers stay contiguous. */
export function parseEvent(raw: string): GEvent | null {
  let v: unknown;
  try {
    v = JSON.parse(raw);
  } catch {
    return null;
  }
  if (typeof v !== 'object' || v === null) return null;
  const e = v as Record<string, unknown>;
  if (typeof e.seq !== 'number' || typeof e.type !== 'string') return null;
  if (typeof e.payload !== 'object' || e.payload === null) return null;
  return e as unknown as GEvent;
}

export const CREDITS_PER_USD = 10_000;
export const creditsToUSD = (c: number): number => c / CREDITS_PER_USD;
