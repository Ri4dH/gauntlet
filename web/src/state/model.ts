// The UI's read model: the same views as internal/proj, folded in the browser
// so that every panel follows the replay scrubber. Plain objects only, so a
// state can be snapshotted with structuredClone.
import type { Draft, GenerationStats, Genome, Mutation, TestCounts, Violation } from './events';

export interface Metrics {
  tickets_merged: number;
  attempts: number;
  escaped_bugs: number;
  bugs_caught: number;
  tokens_total: number;
  cost_total: number;
  profit: number;
  rounds_survived: number;
  generations_survived: number;
  subcontracts_given: number;
  subcontracts_taken: number;
  subcontracts_accepted: number;
}

export const emptyMetrics = (): Metrics => ({
  tickets_merged: 0, attempts: 0, escaped_bugs: 0, bugs_caught: 0, tokens_total: 0, cost_total: 0, profit: 0,
  rounds_survived: 0, generations_survived: 0, subcontracts_given: 0, subcontracts_taken: 0, subcontracts_accepted: 0,
});

export type AgentState = 'idle' | 'bidding' | 'working' | 'reviewing' | 'subcontracting' | 'eliminated';

export interface Agent {
  id: string;
  name: string;
  slot: number;
  genomeId: string;
  genome: Genome;
  parents: string[];
  model: string;
  runtime: string;
  generationBorn: number;
  lineage: string;
  alive: boolean;
  state: AgentState;
  eliminatedReason: string;
  eliminatedGeneration: number;
  balance: number;
  currentAttempt: string;
  /** balance after each transfer of the current generation: [seq, balance] */
  balanceHistory: [number, number][];
  /** set while the agent waits for a user decision (Workspace) */
  awaitingUser: boolean;
}

export interface Bid {
  agentId: string;
  round: number;
  price: number;
  confidence: number;
  estTokens: number;
  rationale: string;
  declined: string;
  effective: number;
  won: boolean;
}

export type TicketState = 'created' | 'open' | 'auctioning' | 'assigned' | 'in_progress' | 'submitted' | 'gating'
  | 'in_review' | 'queued' | 'merged' | 'unassignable' | 'awaiting_user';

export const TICKET_COLUMNS: TicketState[] = ['created', 'open', 'auctioning', 'assigned', 'in_progress', 'submitted',
  'gating', 'in_review', 'queued', 'awaiting_user', 'merged', 'unassignable'];

export interface Ticket {
  id: string;
  kind: string;
  title: string;
  description: string;
  acceptanceCriteria: string[];
  difficulty: number;
  bounty: number;
  deps: string[];
  state: TicketState;
  reopened: number;
  escalations: number;
  assignees: string[];
  bids: Bid[];
  attempts: string[];
  mergedAttempt: string;
  mergeCommit: string;
  sourceBugId: string;
  parentAttemptId: string;
  generation: number;
}

export interface Step { step: number; kind: string; label: string; seq: number }
export interface Gate { passed: boolean; visible: TestCounts; hidden: TestCounts; retry: number }
export interface Claim { id: string; reviewerId: string; status: 'submitted' | 'verified' | 'rejected'; reason: string }
export interface Review { reviewerId: string; verdict: string; commentsCount: number; claimsCount: number; claims: Claim[] }

export type AttemptState = 'working' | 'submitted' | 'gating' | 'in_review' | 'queued' | 'merged' | 'failed' | 'cancelled' | 'awaiting_user';

export interface Attempt {
  id: string;
  ticketId: string;
  agentId: string;
  runtime: string;
  raceGroup: string;
  generation: number;
  round: number;
  budgetCredits: number;
  isSub: boolean;
  state: AttemptState;
  failReason: string;
  cancelReason: string;
  steps: Step[];
  submissions: number;
  summary: string;
  filesChanged: number;
  linesAdded: number;
  linesRemoved: number;
  baseCommit: string;
  headCommit: string;
  mergeCommit: string;
  gates: Gate[];
  violations: Violation[];
  conflicts: string[];
  review: Review | null;
  subcontracts: string[];
  tokens: number;
  cost: number;
  userDecision: string;
}

export interface Subcontract {
  id: string;
  contractorAttemptId: string;
  subTicketId: string;
  maxPrice: number;
  agentId: string;
  price: number;
  settled: boolean;
  accepted: boolean;
  reason: string;
}

export interface Generation {
  generation: number;
  baseCommit: string;
  rounds: number;
  ended: boolean;
  stats: GenerationStats | null;
  eliminated: string[];
}

export interface LineageNode {
  id: string;
  model: string;
  generationBorn: number;
  parents: string[];
  fitness: Record<number, number>;
  eliminatedAt: number;
  eliminatedReason: string;
  agents: string[];
  genome: Genome | null;
  bred: { crossover: Record<string, string>; mutations: Mutation[]; changeNote: string } | null;
}

export interface Season {
  id: string;
  mode: string;
  seed: number;
  control: string;
  configHash: string;
  generation: number;
  round: number;
  started: boolean;
  ended: boolean;
  endReason: string;
  spendCredits: number;
  lastSeq: number;
}

export interface Request { id: string; text: string; draft: Draft | null; confirmed: boolean }

export interface State {
  season: Season;
  agents: Record<string, Agent>;
  agentOrder: string[];
  /** agent -> generation -> metrics */
  agentGen: Record<string, Record<number, Metrics>>;
  tickets: Record<string, Ticket>;
  ticketOrder: string[];
  attempts: Record<string, Attempt>;
  subs: Record<string, Subcontract>;
  claims: Record<string, { attemptId: string; reviewerId: string }>;
  generations: Generation[];
  lineage: Record<string, LineageNode>;
  agentGenome: Record<string, string>;
  balances: Record<string, number>;
  /** generation -> agent -> fitness (docs/economy.md, "Fitness") */
  fitness: Record<number, Record<string, number>>;
  escrowOwner: Record<number, Record<string, string>>;
  bidding: Record<string, boolean>;
  requests: Record<string, Request>;
  requestOrder: string[];
  bugs: Record<string, { tests: string[]; agentId: string; attemptId: string }>;
}

export function newState(): State {
  return {
    season: { id: '', mode: '', seed: 0, control: '', configHash: '', generation: 0, round: 0, started: false, ended: false,
      endReason: '', spendCredits: 0, lastSeq: 0 },
    agents: {}, agentOrder: [], agentGen: {}, tickets: {}, ticketOrder: [], attempts: {}, subs: {}, claims: {},
    generations: [], lineage: {}, agentGenome: {}, balances: {}, fitness: {}, escrowOwner: {}, bidding: {},
    requests: {}, requestOrder: [], bugs: {},
  };
}
