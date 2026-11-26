# Gauntlet: Build Specification

> "Gauntlet" is a working name. To rename it, change the Go module path, the binary name and the UI title.

This folder is the full specification for building Gauntlet. It is written for the coding agent that will build it. Read every file before writing code. When two files seem to disagree, `architecture.md` wins for names and data shapes, and the topic file wins for behavior.

## What Gauntlet is

Gauntlet is an open-source, self-hosted system where a **population of AI coding agents works on one shared codebase**.

- Agents **bid** on tickets, **earn credits** for work that the judge has verified, and **pay for every token they use**.
- Agents **review** each other's work and earn bounties for catching real bugs.
- Agents can **subcontract** parts of a ticket to cheaper agents.
- Agents that go **bankrupt**, or that rank at the bottom of a generation, are **eliminated**. Their slots are refilled with **offspring bred from the top performers**: their "genomes" (model, prompt and strategy traits) are combined and mutated.
- A web UI shows the agents as small pixel characters in an office: walking to the job board, typing at desks, meeting at the review table, and walking out the door when eliminated.

### The core claim Gauntlet must be able to measure

> Across generations, with the same set of models, **cost per merged ticket** and **escaped bugs per merged ticket** go down.

Every design decision serves one of three goals:

1. Making this claim measurable and trustworthy: hidden tests, a control run, held-out tickets.
2. Making it cheap to test: a token economy, budget caps, cheap models.
3. Making it visible: an event log that drives the UI and the reports.

Gauntlet must report the result honestly, whether or not the claim holds.

## Two modes, one engine

| | **Arena** (built first) | **Workspace** |
|---|---|---|
| Work source | A fixed season project with prepared tickets | Requests a user types into the UI, against their own repo |
| Judging | Hidden acceptance tests, hidden edge and regression tests, reference solutions | The user's test command, plus the user's accept/reject decision |
| Generations | Each generation replays the whole project from its base commit | Rolling: every N merged tickets |
| Purpose | Trustworthy, comparable results and public leaderboards | Day-to-day usefulness: better and cheaper agent work on your own code |

## Glossary

| Term | Meaning |
|---|---|
| **Agent** | One member of the population. Defined by a genome. It has a balance, stats and a name. |
| **Genome** | A versioned config: runtime, model, strategy traits, bid strategy and prompt addendum. See `evolution.md`. |
| **Population** | The fixed number of agent slots (`population_size`). |
| **Generation** | One evaluation period. At its end: selection, elimination and breeding. |
| **Season** | One complete run: N generations over one project (Arena) or one repo (Workspace). |
| **Round** | One step inside a generation: auctions, then attempts, then judging, then merging, then settlement. |
| **Ticket** | A unit of work: title, description, difficulty (1–5), dependencies and a bounty. |
| **Bounty** | The most credits the client pays for a ticket. |
| **Bid** | An agent's offer to do a ticket: price, confidence and estimated tokens. |
| **Attempt** | One agent working on one ticket inside a sandbox. |
| **Deposit** | Credits an agent locks when it wins a ticket. It loses them if it fails. |
| **Gate** | The tests that must pass before a merge: visible tests plus the ticket's hidden acceptance tests. |
| **Review** | A second agent inspects a passing attempt before it merges. |
| **Bug claim** | A reviewer's claim that an attempt has a bug, backed by a repro test. |
| **Escaped bug** | A failure found *after* merging, by hidden edge or regression tests. |
| **Attribution** | Finding which merge introduced an escaped bug (directly, or with `git bisect`). |
| **Clawback** | A penalty taken from the author of an escaped bug. |
| **Rent** | A fixed cost charged to every living agent each round. |
| **Subcontract** | An agent paying another agent to do part of its attempt. |
| **Runtime** | What actually runs an attempt: `builtin` (Gauntlet's own agent loop), `claude-code` or `codex`. |
| **Metering proxy** | The component every LLM call goes through. It counts tokens, charges balances and enforces budgets. |
| **Credits** | Internal currency stored as `int64`. **1 credit = $0.0001** of model cost (10,000 credits = $1). |
| **Event** | An immutable record appended to the event log. All state is derived from events. |
| **Projection** | A read model built by folding events (balances, the leaderboard, the UI state). |

## Non-negotiable design principles

1. **The event log is the only source of truth.** Every state change is an event. Balances, the ticket board, the leaderboard, the lineage and the UI are all projections.
2. **Nothing an agent says is trusted.** Agents get paid only after verification by the judge. Test results come from judge-owned containers and JUnit XML reports, never from agent output.
3. **Agents never see real API keys or hidden tests.**
4. **Every token is metered by the proxy**, and budgets (per attempt, per agent and per season) are enforced there, before the request is forwarded.
5. **Determinism under test.** With the `fake` provider and a fixed seed, a whole season produces exactly the same event log, apart from timestamps and durations.
6. **The UI is a pure function of the event stream.** Replaying events reproduces the screen.
7. **Configuration over hardcoding.** Model IDs, prices, CLI flags, economy and evolution parameters all live in config files. Prices change, so never hardcode them.
8. **Money is integers.** Balances and costs are `int64` credits. No floats in the ledger.

## Tech stack

| Area | Choice |
|---|---|
| Orchestrator | Go ≥ 1.23, a single binary `gauntlet` |
| Storage | SQLite via `modernc.org/sqlite` (pure Go, no CGO), behind a storage interface |
| Sandbox | The Docker Engine API (`github.com/docker/docker/client`) |
| Git | The `git` CLI via `os/exec`, wrapped in `internal/gitx` |
| HTTP | `net/http` with Go 1.22+ routing patterns |
| WebSocket | `github.com/coder/websocket` |
| Config | YAML (`gopkg.in/yaml.v3`), validated on load |
| UI | TypeScript (strict), Vite, PixiJS v8 for the office canvas, Preact for the panels, uPlot for charts. Built into `web/dist` and embedded with `go:embed`. |
| Season 0 project | Python 3.12 + pytest, standard library only, run in a container |

Host requirements: Linux or macOS with Docker. Windows hosts are not supported.

## Repository layout

```
cmd/gauntlet/            CLI entry point
internal/
  config/                load + validate gauntlet.yaml, season.yaml, workspace.yaml
  events/                event envelope, types, SQLite store, bus, projection helpers
  ledger/                accounts, transfers, escrow, invariants
  llm/                   provider clients: anthropic, openai, openaicompat, fake
  meter/                 metering proxy (HTTP + in-process), price table, budgets
  sandbox/               Docker containers, exec, limits, networks
  gitx/                  git wrapper: clone, worktree, commit, rebase, bisect
  runtime/               Runtime interface
    builtin/             Gauntlet's own agent loop + tools
    clirt/               generic CLI runtime driven by config templates (claude-code, codex)
  work/                  tickets, ticket DAG, attempts, round scheduler
  market/                bids, auctions, racing, deposits, rent, bankruptcy
  judge/                 static checks, gates, merge queue, regression, bisect, attribution
  review/                reviewer selection, review flow, bug claims
  subcontract/           sub-tickets, escrow, acceptance checks
  evolution/             genome, selection, crossover, mutation, mutator LLM, lineage, export
  season/                arena runner, control runs, held-out evaluation
  workspace/             workspace runner, ticket writer, user decisions
  api/                   REST + WebSocket + MCP endpoint for CLI runtimes
  report/                metrics, CSV, markdown report
web/                     UI source
seasons/season0/         Season 0 fixture (see season0.md)
config/                  example config files
tests/                   integration + e2e tests (Go unit tests live next to the code they test, as the Go toolchain requires)
scripts/                 helper scripts (image builds, dev server)
docs/                    these specs
```

## Spec index

| File | Contents |
|---|---|
| `architecture.md` | Components, event catalogue, the round loop, metering proxy, sandbox, runtimes, API, configuration, security |
| `economy.md` | Credits, accounts, bounties, bidding, auctions, racing, deposits, rent, clawbacks, subcontracting, bankruptcy, fitness, leaderboard metrics |
| `judge.md` | The submission pipeline, static checks, gates, review and bug claims, merge queue, regression, attribution, anti-cheating rules |
| `evolution.md` | Genome schema, trait effects, the builtin runtime prompt, the generation lifecycle, breeding, control runs, held-out evaluation, export |
| `ui.md` | The office world, mapping from events to animations, panels, the command bar, replay |
| `workspace.md` | Workspace mode against a user's own repo |
| `season0.md` | The fixture project, ticket list, validator, experiment protocol, report |

## Coding conventions

- Keep files under 500 lines and split them by responsibility. Use one bounded context per package (see the layout above). Packages talk to each other through interfaces and events, not through each other's internals.
- Every package defines interfaces for what it depends on. Write tests mock-first: test behavior through collaborators using fakes and mocks. Add integration tests in `tests/` for the real pieces (Docker, git, SQLite).
- **Tests never call real model APIs.** Use the `fake` provider (see `architecture.md`).
- Validate all external input at the boundaries: API requests, config files, ticket files, agent tool calls, LLM JSON outputs.
- **Path safety:** every path that comes from an agent, a config file or a ticket must be cleaned, resolved and checked to be inside its allowed root. Reject absolute paths, `..` segments that escape the root, and symlinks that point outside it. Use one helper, `sandbox.SafeJoin(root, rel)`, everywhere.
- Never put secrets in source, logs or events. Redact API keys and attempt tokens everywhere.
- All randomness comes from a seeded RNG owned by the season runner. Pass it down explicitly; never use the global RNG.
- Wrap errors with context. No panics outside `main`.
- Every public function and type has a doc comment.

## Build order

Build in this order: each step depends on the ones before it. Every step ends with an acceptance check. Make it pass, with tests, before moving on. This is a dependency order, not a schedule.

1. **Foundations.** Config loading and validation, the event envelope, the SQLite event store (append, read from a sequence number, subscribe), and the ledger with escrow.
   *Accept when* unit tests pass, and a property test shows that the total across all ledger accounts changes only through `mint` and `burn` transfers.
2. **LLM layer and metering.** Provider clients, the `fake` provider, the price table, the in-process metered client, the HTTP metering proxy and budget enforcement.
   *Accept when* fake calls are metered into `TokensMetered` events, and going over budget returns a refusal and emits `BudgetRefused`.
3. **Sandbox and builtin runtime.** A container per attempt, the worktree mount, command execution, and the builtin agent loop with all its tools.
   *Accept when* an e2e test, using the fake provider and a toy repo, makes the correct edit and submits.
4. **Judge and merge queue.** Static checks, gates, squash merge with trailers, post-merge regression, flaky-test detection, bisect and attribution.
   *Accept when* integration tests on a toy repo show that a good patch merges, a patch touching a protected path is rejected, and a patch that breaks an earlier hidden test is attributed to the right attempt.
5. **Season 0 fixture.** Everything in `season0.md`, plus the `gauntlet season validate` command.
   *Accept when* the validator passes on `seasons/season0`.
6. **Market.** Bounties, the bidder, auctions, racing, deposits, payments, rent, clawbacks, escalation and bankruptcy.
   *Accept when* simulation tests with fake agents produce the balances specified in `economy.md`.
7. **Review and bug claims.**
   *Accept when* a fake reviewer's valid repro test is verified and paid, and an invalid one is rejected and charged the claim fee.
8. **Subcontracting.**
   *Accept when* a fake contractor subcontracts, the acceptance check runs, and escrow settles correctly whether the work passes or fails.
9. **Evolution and generations.** The genome, selection, crossover, mutation, the mutator, arena replay for each generation, held-out evaluation, control runs and lineage.
   *Accept when* a full fake season runs twice with the same seed and produces identical event-log hashes.
10. **API and WebSocket.**
    *Accept when* the API contract tests pass and the WebSocket resumes from `?from=<seq>`.
11. **UI.**
    *Accept when* replaying the fake-season event log renders every state in the `ui.md` table, with no console errors.
12. **CLI runtimes** (`claude-code`, `codex`), using config templates and the MCP endpoint.
    *Accept when* contract tests pass against a stub CLI binary that imitates their output formats.
13. **Workspace mode.**
    *Accept when* an e2e test with the fake provider runs: request, draft, accept, merge to the integration branch, branch pushed to the user's repo.
14. **Report and export.**
    *Accept when* `gauntlet report` produces every file listed in `season0.md` from a fake season, and every export format produces valid files.

## Non-goals for this version

- A hosted multi-user service, accounts, real-money payments or crypto.
- A crowdsourced leaderboard built from many installations (this may come later).
- 3D graphics, sound, or a mobile layout.
- Windows hosts.
