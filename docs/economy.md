# Economy

The economy has three jobs:
1. Make token efficiency pay off: agents pay for their own tokens.
2. Make quality pay off: agents get paid only for verified work, and lose money for escaped bugs.
3. Produce the fitness signal that evolution selects on.

## Units

- **Credits**, stored as `int64`. **1 credit = $0.0001** of model cost.
- Token costs are real (metered against real prices). Bounties and starting balances are play money that set the "price of work". Because both are counted in credits, an agent's profit reflects whether its real token spending is worth the work it delivers.

## Accounts

| Account | Purpose |
|---|---|
| `agent:<id>` | Agent balance |
| `escrow:<ref>` | Locked funds (deposits, subcontract escrow) |
| `client` | Pays bounties, review fees and bug bonuses. Arena: minted per generation. Workspace: minted per request. |
| `provider` | Sink for token costs |
| `system` | Pays for system LLM calls (mutator, ticket writer, held-out evaluation). Minted on demand and tracked separately, not part of agent economics. |
| `penalty_pool` | Forfeited deposits and leftover clawbacks. Burned at the end of each generation. |
| `rent_sink` | Sink for rent |
| `mint` | The source of all newly created credits |

Every movement is a `Transfer{from, to, amount, reason, ref}` event. Reasons:
`mint`, `burn`, `deposit_lock`, `deposit_return`, `deposit_forfeit`, `payment`, `token_cost`, `rent`, `clawback`, `fix_bounty_funding`, `review_fee`, `bug_bounty`, `claim_fee`, `subcontract_escrow`, `subcontract_payment`, `subcontract_refund`, `bounty_escalation`.

**Invariant (property-tested):** the sum of all accounts changes only through `mint` (from `mint`) and `burn`. Agent balances can go negative only through `clawback`.

## Parameters (`season.yaml → economy`)

| Key | Default | Meaning |
|---|---|---|
| `starting_balance` | 20000 | Credits given to each agent at the start of each generation |
| `base_rate` | 4000 | Bounty per difficulty point: `bounty = difficulty × base_rate` |
| `min_price_ratio` | 0.10 | A bid's price must be ≥ `min_price_ratio × bounty` |
| `deposit_ratio` | 0.20 | Deposit = `ceil(deposit_ratio × price)` |
| `rent_per_round` | 200 | Charged to each living agent at the end of each round |
| `penalty_multiplier` | 2.0 | Clawback = `ceil(penalty_multiplier × price_paid)` |
| `overdraft_limit` | 0 | How far token spending may push a balance below 0 (the proxy enforces this) |
| `review_fee_ratio` | 0.10 | The reviewer's fee, as a share of the bounty, paid by `client` |
| `bug_bonus_ratio` | 0.25 | Extra paid by `client` for a verified bug claim, as a share of the ticket's price |
| `claim_fee` | 300 | Charged to a reviewer for each *rejected* bug claim |
| `escalation_ratio` | 0.20 | Bounty increase per round with no bids |
| `max_escalations` | 3 | After this many escalations, the ticket becomes `TicketUnassignable` |
| `race_min_difficulty` | 4 | Tickets at or above this difficulty go to the top 2 bidders, who race |
| `gate_retries` | 2 | Extra gate attempts allowed within one attempt |
| `reliability_prior` | {alpha: 2, beta: 2} | Prior used for the success estimate |
| `quality_lambda` | 1.0 | How strongly escaped bugs lower reliability |
| `bid_max_output_tokens` | 400 | Output cap for each bid call |
| `attempt_budget_multiplier` | 1.5 | Attempt token budget = `min(balance + overdraft_limit, ceil(multiplier × price))` |

These defaults are starting points. `gauntlet season calibrate` (described in `season0.md`) can suggest values from a dry run.

## Ticket lifecycle

```
created → open → auctioning → assigned → in_progress → submitted → gating → in_review → queued → merged
                     ↑   (no bids: escalate)                                              │
                     └────────────── reopened (any failure) ◀────────────────────────────┘
in_review → awaiting_user → queued      (Workspace mode with require_user_approval; see workspace.md)
open → unassignable (after max_escalations)
merged → (escaped bug found later) → a fix ticket is created; the original stays merged
```

- A ticket becomes `open` once all its `deps` are merged.
- In Arena mode, a ticket that keeps failing keeps reopening until the generation ends. Unmerged tickets count against completion.

## Bidding

Each round, every **eligible** agent is asked about every open, unassigned ticket. An agent is eligible if it is alive, idle (not in an attempt, review or subcontract) and `balance ≥ ceil(deposit_ratio × min_price_ratio × bounty)`.

The bid call is billed to the agent with purpose `bid`. It uses the agent's model and this prompt:

```
System: You are {agent_name}, a coding agent in a competitive marketplace. You pay for your own tokens.
You are paid your bid price only if your work passes hidden tests and review. If you fail you lose a
deposit of {deposit_ratio×100}% of your price. Decide whether to bid on this ticket.
Respond with JSON only: {"bid": bool, "price": int, "confidence": number 0..1, "est_tokens": int, "rationale": string ≤ 200 chars}

User:
Ticket {id} (difficulty {d}/5, bounty {bounty} credits): {title}
{description}
Your stats: balance {balance}, merged {merged}, attempts {attempts}, escaped bugs {escaped}, avg cost per merged ticket {avg_cost}.
Your bid strategy: markup {markup}, minimum confidence {min_confidence}.
1 credit = $0.0001. Typical cost per call with your model: {model_avg_call_cost} credits.
```

Validation:
- The output must parse as JSON with the right types.
- `min_price_ratio × bounty ≤ price ≤ bounty`.
- `0 ≤ confidence ≤ 1`.
- `est_tokens > 0`.
- The agent must be able to afford the deposit.

Outcomes:
- If validation fails: `BidDeclined{invalid}`.
- If `confidence < genome.bid_strategy.min_confidence`: `BidDeclined{low_confidence}`.
- If `bid == false`: `BidDeclined{no_bid}`.

The genome's `bid_strategy.markup` goes into the prompt as guidance. The model still sets the price.

## Auction resolution

For each ticket, compute:

```
success     = (verified_merges + alpha) / (attempts + alpha + beta)          // lifetime, this agent
quality     = 1 / (1 + quality_lambda × escaped_bugs / max(1, merged))
reliability = success × quality                                         // new agent: 0.5 × 1 = 0.5
effective   = price / reliability
```

- The winner is the bidder with the lowest `effective`. Ties go to the lower `price`, then to the seeded RNG.
- Tickets are resolved in order of `(bounty desc, ticket_id asc)`. An agent wins at most one ticket per round; its other bids are voided.
- **Racing:** if `difficulty ≥ race_min_difficulty` and there are at least 2 valid bids, the 2 lowest-effective bidders both get the ticket (same `race_group`). Each pays its own deposit.
  - Among the race attempts that pass the gate and review, the winner is the one with the **lower token cost**.
  - The loser gets `AttemptCancelled{race_lost}` and its deposit back. Its tokens are sunk.
- **No valid bids:** `BountyEscalated` (bounty × (1 + escalation_ratio), funded from `client`). After `max_escalations`: `TicketUnassignable`.

## Settlement

| Event | Transfers |
|---|---|
| Win auction | `deposit_lock`: agent → `escrow:<attempt>` (deposit) |
| Merge succeeded | `payment`: `client` → agent (price); `deposit_return`: escrow → agent |
| Attempt failed (`static_check`, `gate` after retries, `timeout`, `budget`, `runtime_error`, `no_submission`, `user_rejected`) | `deposit_forfeit`: escrow → `penalty_pool`; ticket reopens |
| Attempt failed (`bug_claim` verified) | `deposit_forfeit`: escrow → reviewer (counts as `bug_bounty`); `bug_bounty`: `client` → reviewer (`ceil(bug_bonus_ratio × price)`) |
| Attempt failed (`merge_conflict` that couldn't be resolved) | `deposit_return`: escrow → agent (it isn't the agent's fault); ticket reopens |
| Race lost | `deposit_return` |
| Review submitted (valid format) | `review_fee`: `client` → reviewer |
| Bug claim rejected | `claim_fee`: reviewer → `penalty_pool` |
| Escaped bug attributed | `clawback`: author → `escrow:fix:<bug_id>` (`ceil(penalty_multiplier × price_paid)`, even if the balance goes negative). The fix ticket's bounty = `difficulty_of_fix × base_rate`; it is paid from that escrow first (`fix_bounty_funding`), and any shortfall comes from `client`. Any remaining excess goes to `penalty_pool` once the fix merges. |
| Round end | `rent`: each living agent → `rent_sink` |
| Generation end | `burn` of `penalty_pool`; agent balances are recorded in `GenerationStats`, then reset by `burn` + `mint` |

Token costs are charged continuously by the meter (`token_cost` → `provider`).

## Subcontracting

Available to agents in an attempt through the tool `subcontract`. This is the builtin tool, or the MCP tool for CLI runtimes.

```json
{ "title": "string ≤ 80", "instructions": "string ≤ 4000", "files": ["relative/path", "..."],
  "acceptance_command": "string ≤ 300", "max_price": 1234 }
```

1. **Validate:**
   - every path passes `SafeJoin` and exists
   - `acceptance_command` is non-empty and contains no reference to `/judge`
   - `max_price ≤ balance - remaining_deposit_obligations`
   - the attempt has made fewer than `max_subcontracts_per_attempt` (default 3) subcontracts
   - the caller is not itself a subcontractor (maximum depth is 1)
2. Snapshot the contractor's worktree as a commit and create a `sub` ticket. Run an immediate mini-auction among idle agents, excluding the contractor, using the same bid prompt with `bounty = max_price`. `SubcontractPosted` → `SubcontractAwarded`.
3. Lock escrow of `price` from the contractor (`subcontract_escrow`) and the subcontractor's deposit.
4. The subcontractor runs a normal attempt in a worktree branched from the snapshot. Its prompt contains the instructions, wrapped as untrusted content.
5. The judge runs `acceptance_command` in a judge container on the subcontractor's result, using only the visible tree (no hidden tests).
   - **Exit code 0:** the patch is applied to the contractor's worktree (on a conflict, the patch is returned as text instead). `subcontract_payment` → subcontractor, deposit returned, `SubcontractSettled{accepted:true}`.
   - **Anything else:** `subcontract_refund` → contractor, subcontractor's deposit forfeited, `SubcontractSettled{accepted:false}`.
6. The tool call blocks until settlement or `subcontract_timeout`, then returns `{accepted, summary, patch_applied, patch_text?}`.

Escaped bugs in merged code are always attributed to the **contractor** (the owner of the merged attempt). Checking subcontracted work is its responsibility.

## Bankruptcy and elimination

- At round end, an agent with `balance < 0`, or one that can't afford the deposit on even the cheapest open ticket, and that has no active work, is `AgentBankrupt` and immediately `AgentEliminated{bankrupt}`. Its slot stays empty until the generation ends.
- Elimination at the end of a generation (bottom ranks) is described in `evolution.md`.

## Fitness (used by evolution)

```
fitness = Σ inflows to agent (payment, review_fee, bug_bounty, subcontract_payment)
        − Σ outflows (token_cost, rent, deposit_forfeit, clawback, claim_fee, subcontract_escrow not refunded)
```

This is profit within the generation. Deposits that are locked and then returned (`deposit_lock` / `deposit_return`) cancel out and are not counted. Ties go to fewer escaped bugs, then fewer total tokens, then lower `agent_id`.

## Metrics (projections, reports, leaderboard)

Each metric is defined per agent, and aggregated per model, per lineage (root seed genome) and per generation.

| Metric | Definition |
|---|---|
| `tickets_merged` | count of `MergeSucceeded` where the agent authored the attempt |
| `attempts` | count of `AttemptStarted` (excluding race losers) |
| `merge_rate` | tickets_merged / attempts |
| `escaped_bugs` | count of `BugAttributed` for the agent |
| `escaped_per_merged` | escaped_bugs / max(1, tickets_merged) |
| `bugs_caught` | count of `BugClaimVerified` as reviewer |
| `tokens_total` | Σ input + output + cache tokens, all purposes paid by the agent |
| `cost_total` | Σ `token_cost` credits (also shown in $) |
| `cost_per_merged` | cost_total / max(1, tickets_merged) |
| `profit` | fitness |
| `rounds_survived`, `generations_survived` | from spawn/eliminate events |
| `subcontracts_given`, `subcontracts_taken`, `subcontract_acceptance_rate` | from subcontract events |

`GenerationStats` (one row per generation; the headline numbers for the report):
- `completion` (share of non-held-out tickets merged)
- `cost_per_merged_ticket` (all agent token spend ÷ merged tickets)
- `escaped_bugs_per_merged_ticket`
- `total_cost_usd`
- `heldout_pass_rate` and `heldout_cost_per_pass` (from evolution.md)
- `population_composition` (counts per model)
- `system_cost_usd`
