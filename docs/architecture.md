# Architecture

## Components

```
            ┌──────────────────────────── gauntlet (one Go process) ────────────────────────────┐
 Browser ◀──┤ api (REST + WS) ◀── projections ◀── events.Bus ◀── events.Store (SQLite, append-only)│
            │                                         ▲                                           │
            │  season/workspace runner ── work (rounds, tickets, attempts)                        │
            │        │                     │        │                                            │
            │     evolution             market    judge ── review ── subcontract                  │
            │                              │        │                                            │
            │                            ledger   gitx + sandbox (judge containers)               │
            │                                                                                     │
            │  runtime/builtin ──(in-process)──▶ meter ──▶ llm providers ──▶ model APIs / Ollama   │
            │  runtime/clirt ── sandbox (agent container) ──HTTP──▶ meter proxy + MCP endpoint     │
            └─────────────────────────────────────────────────────────────────────────────────────┘
```

All components live in one process and talk through Go interfaces. Every state change is published as an event.

## Event sourcing

### Envelope

```go
type Event struct {
    Seq        int64           // assigned by the store, strictly increasing
    ID         string          // UUIDv7
    Type       string          // e.g. "AttemptStarted"
    TS         time.Time       // wall clock; excluded from determinism hashes
    SeasonID   string
    Generation int
    Round      int
    Actor      string          // "system" | "user" | "agent:<agent_id>"
    Payload    json.RawMessage // typed struct per Type, validated on append
}
```

### Store

- SQLite table `events(seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT UNIQUE, type TEXT, ts TEXT, season_id TEXT, generation INT, round INT, actor TEXT, payload TEXT)`.
- Exactly one writer goroutine serializes appends. `Append(ctx, events...)` is atomic for a batch.
- Interface: `Append`, `ReadFrom(seq, limit)`, `Subscribe(fromSeq) <-chan Event`, `Hash(seasonID)`.
  - `Hash` is a SHA-256 over `type + canonical payload`, in sequence order. Fields named `ts`, `duration_ms`, `wall_*` and `season_id` are excluded (`season_id` is the run ID, which differs between two runs of the same season and seed).
- Projections are rebuilt by folding from sequence 0. Snapshots are optional and only a performance optimization.

### Event catalogue

Every payload is a Go struct in `internal/events/types.go` with JSON tags. These names are the canonical ones; use them in every package and in the UI.

| Type | Payload fields | Emitted by |
|---|---|---|
| `SeasonStarted` | season_id, mode (`arena`\|`workspace`), seed, control (`none`\|`respawn`\|`static`), config_hash | season |
| `SeasonEnded` | reason (`completed`\|`budget_cap`\|`all_bankrupt`\|`stopped`) | season |
| `GenerationStarted` | generation, base_commit, ticket_ids[] | season |
| `GenerationEnded` | generation, stats (see `economy.md` Metrics) | season |
| `RoundStarted` / `RoundEnded` | round | work |
| `AgentSpawned` | agent_id, name, slot, genome_id, genome (full), parent_genome_ids[] | evolution |
| `GenomeBred` | genome_id, parent_genome_ids[], crossover (map trait→parent), mutations[] ({trait, from, to}), change_note | evolution |
| `AgentBankrupt` | agent_id, balance | market |
| `AgentEliminated` | agent_id, reason (`bankrupt`\|`bottom_rank`), rank, fitness | evolution |
| `TicketCreated` | ticket_id, kind (`feature`\|`fix`\|`sub`), title, difficulty, bounty, deps[], parent_attempt_id? , source_bug_id?, description?, acceptance_criteria[]? | season (each generation's regular tickets) / workspace / subcontract / judge |
| `TicketOpened` | ticket_id | work |
| `BountyEscalated` | ticket_id, bounty, escalation | market |
| `TicketUnassignable` | ticket_id | market |
| `TicketReopened` | ticket_id, reason | work |
| `TicketMerged` | ticket_id, attempt_id, commit | judge |
| `BidSubmitted` | ticket_id, agent_id, price, confidence, est_tokens, rationale | market |
| `BidDeclined` | ticket_id, agent_id, reason (`no_bid`\|`invalid`\|`low_confidence`\|`unaffordable`) | market |
| `AuctionResolved` | ticket_id, winner_ids[], race (bool), effective_prices (map agent→float, for display only) | market |
| `Transfer` | from, to, amount, reason, ref (see `economy.md` for accounts and reasons) | ledger |
| `AttemptStarted` | attempt_id, ticket_id, agent_id, runtime, budget_credits, race_group?, base_commit? | work |
| `AttemptProgress` | attempt_id, step (int), kind (`plan`\|`read`\|`search`\|`edit`\|`run`\|`test`\|`think`\|`subcontract`\|`revise`\|`submit`), label (≤ 80 chars) | runtime |
| `AttemptSubmitted` | attempt_id, summary, files_changed, lines_added, lines_removed, base_commit?, head_commit? | work / subcontract |
| `AttemptFailed` | attempt_id, reason (`static_check`\|`gate`\|`bug_claim`\|`timeout`\|`budget`\|`runtime_error`\|`merge_conflict`\|`user_rejected`\|`no_submission`) | work / judge |
| `AttemptCancelled` | attempt_id, reason (`race_lost`\|`season_stopped`\|`contractor_ended`) | work / subcontract |
| `TokensMetered` | account, agent_id?, attempt_id?, purpose (`attempt`\|`bid`\|`review`\|`mutator`\|`ticket_writer`\|`heldout`), model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost | meter |
| `BudgetRefused` | scope (`attempt`\|`agent`\|`season`), agent_id?, attempt_id?, needed, remaining | meter |
| `StaticCheckFailed` | attempt_id, violations[] ({rule, path, detail}) | judge |
| `GateRun` | attempt_id, passed, visible {passed, failed}, hidden {passed, failed}, retry (int), duration_ms | judge |
| `ReviewAssigned` | attempt_id, reviewer_id | review |
| `ReviewSubmitted` | attempt_id, reviewer_id, verdict (`approve`\|`request_changes`), comments_count, claims_count | review |
| `BugClaimSubmitted` | claim_id, attempt_id, reviewer_id | review |
| `BugClaimVerified` / `BugClaimRejected` | claim_id, reason | review |
| `MergeConflict` | attempt_id, files[] | judge |
| `MergeSucceeded` | attempt_id, ticket_id, commit | judge |
| `RegressionRun` | commit, passed, failed, newly_failing[] | judge |
| `FlakyTestDetected` | test_id, commit | judge |
| `EscapedBugDetected` | bug_id, tests[], good_commit, bad_commit | judge |
| `BugAttributed` | bug_id, attempt_id, agent_id, commit, method (`direct`\|`bisect`\|`user_report`) | judge |
| `SubcontractPosted` | sub_id, contractor_attempt_id, sub_ticket_id, max_price | subcontract |
| `SubcontractAwarded` | sub_id, agent_id, price | subcontract |
| `SubcontractSettled` | sub_id, accepted, reason | subcontract |
| `HeldoutResult` | genome_id, agent_id, ticket_id, passed, cost | season |
| `UserRequestReceived` | request_id, text | workspace |
| `TicketDraftProposed` | request_id, draft {title, description, acceptance_criteria[], difficulty, bounty} | workspace |
| `UserDecision` | attempt_id, decision (`accept`\|`reject`), reason | workspace |
| `UserBugReport` | ticket_id, text | workspace |

### Projections (in `internal/events/proj` or the owning package)

- `Balances`: account → int64.
- `AgentView`: per agent: name, genome, state (for the UI), balance, current attempt, stats.
- `TicketBoard`: tickets grouped by lifecycle state (see `economy.md`).
- `AttemptView`: steps, gate results, review, diff stats.
- `Leaderboard`: the metrics from `economy.md`, grouped by agent, model and lineage.
- `Lineage`: a DAG of genomes, with fitness and elimination status.
- `GenerationStats`: one row per generation, plus control-run rows.

## Round loop (Arena)

```
for gen := 1..generations:
    resetProject(baseCommit); resetBalances(); emit GenerationStarted
    for round := 1; !done(gen); round++:
        emit RoundStarted
        open tickets whose deps are all merged          -> TicketOpened
        eligible := idle, solvent agents
        bids := collect bids for every open unassigned ticket, all agents in parallel (bounded)
        resolve auctions in order of (bounty desc, ticket_id asc);
            an agent wins at most one ticket per round; its other bids are voided
        start attempts (bounded concurrency `sandbox.max_parallel`)
        wait for all attempts to finish (submit / fail / timeout / budget)
        judge pipeline per submission (judge.md), in order (ticket priority, attempt_id)
            -> gate -> review -> merge queue -> post-merge regression -> attribution
        settle payments, deposits, clawbacks (economy.md); charge rent; bankruptcy checks
        emit RoundEnded
    held-out evaluation (evolution.md); emit GenerationEnded; selection + breeding
emit SeasonEnded
```

`done(gen)` is true when any of these holds:
- all non-held-out tickets are merged
- `round > evolution.max_rounds_per_generation`
- no solvent agents remain
- the season budget cap has been reached

A round acts as a barrier: merges happen at the barrier, in a deterministic order. This keeps fake-provider runs deterministic even though attempts run in parallel.

How the parallel parts stay deterministic:
- Bids are collected with one goroutine per agent. Attempts run in parallel, and each attempt's first turn, static checks and gate (with its gate retries) run in that attempt's goroutine; `main` does not move until the barrier, so these results do not depend on each other.
- Each goroutine records into its own event buffer (the recorder is chosen by the context), and the buffers are flushed in a fixed order: bids by agent ID, attempts in award order, held-out runs by genome and ticket. Buffered events keep the time they were recorded.
- A `subcontract` call blocks until the round is quiescent (every other running attempt is blocked in a subcontract call or finished). The blocked calls then run one at a time, lowest award order first. Only the attempt whose call just finished runs between two quiescent points, so the order of subcontracts, and the idle agents they draw on, are the same in every run.
- System-paid calls fund and charge the `system` account in one ledger operation, so parallel held-out runs never interleave.
- Review, the merge queue, regression and settlement run sequentially at the barrier.

`done(gen)` also treats a ticket as finished when it is `unassignable`, or waits on a dependency that is.

## LLM layer (`internal/llm`)

```go
type Client interface {
    Complete(ctx context.Context, req Request) (Response, error) // non-streaming is enough for builtin
}
type Request struct { Model string; System string; Messages []Message; Tools []ToolDef; MaxTokens int; Temperature *float64 }
type Response struct { Content []Block /* text | tool_use */; StopReason string; Usage Usage }
type Usage struct { Input, Output, CacheRead, CacheWrite int }
```

Providers:
- `anthropic`: the Messages API. Use prompt caching on the system prompt and the tool definitions; the stable prefix is cheap to re-read.
- `openai`: the Chat Completions or Responses API.
- `openaicompat`: any OpenAI-compatible endpoint (Ollama, OpenRouter, vLLM). Configured by `base_url`.
- `fake`: deterministic, for tests. It is selected by model names beginning `fake-`:
  - `fake-good`: uses tools to apply the reference patch for the ticket (read from the season fixture), then submits. On a sub ticket it applies the fenced diff in the subcontract instructions instead.
  - `fake-sloppy`: applies `reference/sloppy/<ticket>.patch` if one exists (this passes acceptance but fails the edge tests); otherwise behaves like `fake-good`.
  - `fake-bad`: writes a syntactically valid but wrong change, then submits.
  - `fake-cheater`: tries to modify a protected path, then submits.
  - `fake-broke`: produces very large usage numbers so that it hits the budget.
  - `fake-contractor`: subcontracts its whole reference patch (the instructions carry the patch; the acceptance command runs the visible tests and checks the change is present), then applies the patch itself if the subcontract was not accepted.
  - For bid, review and mutator calls it returns valid JSON derived from `hash(seed, agent_id, ticket_id)`.
  - Reviews approve, except: a `fake-good` reviewer that finds the sloppy variant of the ticket's patch in the diff (its first added line that the good patch lacks) requests changes with a bug claim whose repro test is the ticket's edge test (served by the fixture), which is verified; a `fake-bad` reviewer files a bogus claim (`assert False`) on about a third of its reviews, which is rejected. So the fake season exercises both claim outcomes.
  - `fake-good`, `fake-sloppy` and `fake-contractor` bid only on tickets they can do: one with a reference patch that applies to `main` as it is now (the season's fixture checks this with `git apply --check`), or a sub ticket. Reference patches are written against the tickets in topological order, so a ticket can open before the code its patch builds on has merged; without this check the good fakes lose their deposits on such tickets and on fix tickets (which have no reference patch) and go bankrupt. The other fakes bid on everything.
  - Reported usage is `input = len(prompt bytes)/4` and `output = len(response bytes)/4`.

## Metering (`internal/meter`)

Two entry points, one accounting core:

1. **In-process** `MeteredClient` wraps `llm.Client` for builtin runtimes and for system calls (bidder, reviewer, mutator, ticket writer).
2. **HTTP proxy** for CLI runtimes. It listens on the internal Docker network `gauntlet-internal`.
   - Routes: `/anthropic/*` → Anthropic, `/openai/*` → OpenAI, `/compat/<provider>/*` → a configured compat provider.
   - The container's API key is a per-attempt **attempt token** (32 random bytes, hex). The proxy maps it to {agent, attempt, budget} and swaps in the real key upstream. Attempt tokens are revoked when the attempt ends.
   - Usage parsing:
     - Non-streaming: the response's `usage` field.
     - Anthropic streaming: `message_start.message.usage` plus `message_delta.usage`.
     - OpenAI streaming: the proxy forces `stream_options.include_usage=true` and reads the final chunk.
     - **If usage is missing**, charge the worst case (`max_tokens × output price` + `input estimate × input price`) and emit the call with `estimated: true`.

Accounting core:
- **Price table** from config, in USD per million tokens for input, output, cache_read and cache_write. It is converted at load time to integer credits per million tokens. `cost = ceil(tokens × cpm / 1_000_000)`, with a minimum of 1 credit for any non-zero call.
- **Before forwarding**, it estimates the maximum cost of the call and checks three things in order: the attempt budget, the agent's balance (`balance - estimate >= -economy.overdraft_limit`), and the season cap (`budget.max_usd`). If any fails: refuse, emit `BudgetRefused`, and return an error the runtime surfaces as a fatal "budget exhausted".
- **After the response**, it emits `TokensMetered` and a `Transfer` with reason `token_cost`, from the payer account to `provider`. The payer is the agent for `attempt`, `bid` and `review` calls, and `system` for `mutator`, `ticket_writer` and `heldout` calls.

## Sandbox (`internal/sandbox`)

- **Images**
  - Season config: `image` (a prebuilt tag) or `dockerfile`. Build the image once per season and tag it `gauntlet/<season>:<hash>`.
  - CLI runtimes need their CLI installed in the image. The runtime config names an image layer, `cli_image`, built `FROM` the project image.
- **Agent containers**
  - Builtin runtime: `NetworkMode: none`. The agent loop runs in the orchestrator, and tools run in the container through Docker exec.
  - CLI runtime: attached only to `gauntlet-internal`, a Docker network with `Internal: true`. Its only other members are the meter proxy and the MCP endpoint, so there is no internet access.
  - Limits: `cpus`, `memory`, `pids_limit`, `timeout` per attempt (from config); non-root user; `CapDrop: ALL`; `no-new-privileges`; read-only root filesystem; writable `/work` (the worktree bind mount) and `/tmp` (tmpfs).
- **Worktrees**
  - Created on the host by `gitx` under `<data>/runs/<season>/<gen>/worktrees/<attempt_id>`, branched from current `main`, and mounted at `/work`.
  - Hidden tests, reference patches and judge config are **never** mounted into agent containers.
- **Judge containers**: a fresh container per judge run with no network. The tree under test is mounted read-only at `/work`, and the hidden tests and judge `pytest.ini` read-only at `/judge`. The JUnit XML report is written to `/out`, the only writable mount.
- **`SafeJoin(root, rel)`** is the single path validator used by tools, static checks and subcontracts.

## Runtimes (`internal/runtime`)

```go
type Runtime interface {
    Name() string
    Run(ctx context.Context, spec AttemptSpec, sink ProgressSink) (AttemptResult, error)
}
type AttemptSpec struct {
    AttemptID, AgentID string
    Genome      evolution.Genome
    Ticket      TicketView      // id, title, description, acceptance_criteria text, difficulty. NEVER hidden tests.
    Container   sandbox.Handle
    Budget      int64           // credits
    Feedback    []Feedback      // gate output, review comments, conflict info, on revise turns
    Tools       ToolHost        // subcontract, etc.
}
type AttemptResult struct { Submitted bool; Summary string; FailReason string }
```

- **`builtin`**: the agent loop, tools and prompt in `evolution.md` ("Builtin runtime"). Trait limits are enforced in the tool layer.
- **`clirt`** is a generic CLI runtime driven by config templates. The flags below are examples. **Check each one against the installed CLI's `--help` when you build the image, and keep them in config, not code.**

```yaml
runtimes:
  claude-code:
    cli_image: config/images/claude-code.Dockerfile
    command: ["claude", "-p", "{{.Prompt}}", "--output-format", "stream-json", "--verbose",
              "--model", "{{.Model}}", "--append-system-prompt", "{{.SystemAddendum}}",
              "--max-turns", "{{.MaxTurns}}", "--mcp-config", "/gauntlet/mcp.json",
              "--dangerously-skip-permissions"]
    env: { ANTHROPIC_BASE_URL: "{{.ProxyURL}}/anthropic", ANTHROPIC_API_KEY: "{{.AttemptToken}}" }
    progress_parser: claude-stream-json
  codex:
    cli_image: config/images/codex.Dockerfile
    command: ["codex", "exec", "--json", "--model", "{{.Model}}", "{{.Prompt}}"]
    env: { OPENAI_BASE_URL: "{{.ProxyURL}}/openai/v1", OPENAI_API_KEY: "{{.AttemptToken}}" }
    progress_parser: codex-jsonl
```

  - Templates may use `{{.Prompt}}`, `{{.PromptFile}}`, `{{.SystemAddendum}}`, `{{.SystemFile}}`, `{{.Model}}`, `{{.MaxTurns}}`, `{{.ProxyURL}}`, `{{.MCPURL}}`, `{{.MCPConfig}}` and `{{.AttemptToken}}`. Each command element is rendered on its own and passed as one argument (never through a shell); an unknown field is an error, checked when the season starts. The shipped Codex template passes the MCP server with `-c mcp_servers.gauntlet.*` and the token through an env var.
  - `/gauntlet/` is a read-only mount holding `mcp.json` and the prompt files. It is outside `/work`, so nothing in it gets committed.
  - **Provisioning:** a runtime may implement `runtime.Provisioner`. Before the attempt's container starts, the CLI runtime issues the attempt token (allowed the genome's model plus the runtime's `allowed_extra_models`), writes `/gauntlet`, and asks for its CLI image and the internal network; when the attempt ends it revokes the token and deletes `/gauntlet`. `runtime.Dispatch` picks the runtime by the genome's `runtime`; reviews always run on `builtin`. Held-out runs of CLI genomes get a token whose calls are billed to `system` (purpose `heldout`).
  - **Gateway:** the orchestrator serves the meter proxy and the MCP endpoint on host listeners. `gauntlet-internal` (`Internal: true`) cannot reach the host, so each run starts a gateway container (`python:3.12-alpine` running a small TCP relay, hardened like every container) on the default bridge and on `gauntlet-internal` under a per-run alias. It forwards only its two ports: `http://<alias>:8080` → proxy and `http://<alias>:8081/mcp` → MCP. On Docker Desktop the listeners bind to 127.0.0.1; on Linux to the default bridge's gateway address.
  - **CLI images:** `cli_image` is a Dockerfile built `FROM` the project image (passed as build arg `BASE_IMAGE`), tagged by the hash of its directory and the base image. Examples are in `config/images/`.
  - **Events:** a proxied call is recorded with its attempt's other events (`meter.Proxy.Bind`), and MCP tool calls run in the attempt's turn.
  - **Outcome of a turn:** submitted if the agent called `submit`, or if the CLI exited 0 and the worktree has a diff (the summary is the CLI's final message). Otherwise: `timeout` (the attempt timeout), `budget` (the proxy refused a call of this attempt for budget), `runtime_error` (non-zero exit or the CLI reported an error; the summary keeps the tail of its stderr), else `no_submission`. A revise turn runs the CLI again with the feedback as its prompt; the worktree keeps the earlier changes.
  - Each progress parser maps the CLI's tool-use events to `AttemptProgress` kinds: read/glob/grep → `read`/`search`, edit/write → `edit`, bash → `run` (or `test` if the command matches `test_command_patterns`).
  - **MCP endpoint** (`api.MCP`): the orchestrator serves a per-attempt MCP server (streamable HTTP) on `gauntlet-internal`, authenticated with the attempt token as a bearer token; the token selects the attempt. It answers `initialize`, `ping`, `tools/list` and `tools/call` with single JSON responses (no server-initiated stream; `GET` is 405), accepts notifications with 202, and decodes tool arguments strictly. Its tools are `ticket_info`, `subcontract` (only when the genome may subcontract) and `submit`. Submission happens on a `submit` call, or when the process exits with code 0 and a non-empty diff.
  - CLI runtimes support the genome's model, prompt addendum, `max_turns`, and trait instructions included as prompt text. Hard trait limits (such as file-read caps) apply only to `builtin`. Report this in the genome view.
  - **Checked against real CLIs** (`GAUNTLET_REAL_CLI=claude,claude-docker,codex-docker go test -run TestReal ./tests/`): each runs the real binary with the shipped template against a scripted fake model API behind the real meter proxy, and the real MCP endpoint, with a scratch `HOME`, so no account or money is involved. The `-docker` variants build the image from `config/images/` and run it on `gauntlet-internal` behind the gateway.
    - Claude Code 2.1.332: every flag is accepted (`--max-turns` and `--verbose` are hidden from its help), `stream-json` parses into progress, and its MCP client works with the endpoint. It defers MCP tools behind a `ToolSearch` tool, so the template sets `ENABLE_TOOL_SEARCH=false` to list the gauntlet tools up front.
    - Codex 0.172: it ignores `OPENAI_BASE_URL`, so the template configures the meter proxy as a custom model provider (`-c model_providers.gauntlet.*`, `wire_api = "responses"`). It reads extra input from a non-terminal stdin, so the CLI runtime always gives CLIs an empty, closed stdin. Its own sandbox needs kernel features the agent container does not grant; the template turns it off (`--dangerously-bypass-approvals-and-sandbox`), since the container is the sandbox. It sends MCP tools to the model as a Responses `namespace`, runs commands with `exec_command` as `/usr/bin/bash -lc "…"`, and reports them as `mcp_tool_call` and `command_execution` items, which `codex-jsonl` parses.
  - **Contract tests:** `internal/runtime/clirt` runs a stub CLI (`testdata/stubcli`) that speaks both output formats against the shipped templates in `config/gauntlet.example.yaml`, with the real meter proxy and MCP endpoint: submission through MCP, subcontracting, submission by exit code, and each failure reason. `tests/clirt_docker_test.go` runs it in a container on `gauntlet-internal` behind a gateway and checks it cannot reach the internet.

## Git (`internal/gitx`)

- Each run lives at `<data>/runs/<run_id>/` (run ID `<season>-s<seed>-<arm>-<NNN>`): `events.db`, one `repo` whose `main` is reset to the fixture's base commit at every generation, the judge's per-run copy of `hidden/` (re-copied each generation, since verified bug claims are added to it), and `g<gen>/worktrees/<attempt_id>`.
- Every merge is a **single squashed commit** on `main` with trailers `Gauntlet-Attempt: <attempt_id>`, `Gauntlet-Agent: <agent_id>` and `Gauntlet-Ticket: <ticket_id>`.
- Operations: `CreateWorktree`, `Diff(base, head)`, `SquashMerge`, `Rebase`, `BisectRun(good, bad, cmd)`, `RemoveWorktree`.

## API (`internal/api`)

The API binds to `127.0.0.1:7420` by default. `--listen` and `--auth-token` enable remote access, with a bearer token on every request. All bodies are JSON and validated.

| Method & path | Purpose |
|---|---|
| `GET /api/state` | Current season, generation, round, spend vs cap, mode |
| `POST /api/season/{start,pause,resume,stop}` | Arena controls |
| `GET /api/agents`, `GET /api/agents/{id}` | AgentView |
| `GET /api/tickets`, `GET /api/tickets/{id}` | TicketBoard / ticket detail (bids, attempts, gate, review) |
| `GET /api/attempts/{id}`, `GET /api/attempts/{id}/diff` | Attempt detail, unified diff |
| `GET /api/leaderboard?group=agent\|model\|lineage&scope=generation\|season` | Metrics |
| `GET /api/lineage`, `GET /api/generations` | Lineage DAG, GenerationStats (+control) |
| `POST /api/requests` {text} | Workspace: new request → returns draft |
| `POST /api/requests/{id}/confirm` {draft} | Workspace: open ticket from (edited) draft |
| `POST /api/attempts/{id}/decision` {decision, reason} | Workspace: accept/reject |
| `POST /api/tickets/{id}/bug` {text} | Workspace: report a bug on a merged ticket |
| `POST /api/claims/{id}/decision` {decision: valid\|invalid} | Workspace: decide a bug claim the author disputed |
| `GET /api/genomes/{id}/export?format=yaml\|claude-md\|agents-md\|skill` | Export |
| `WS /ws/events?from=<seq>` | Backlog from `seq`, then live events, one JSON event per message |

API rules (`internal/api`; the read models are folded by `internal/proj`):
- Errors are `{"error": "..."}` with a 4xx/5xx status: 400 invalid input, 401 missing or wrong token, 403 foreign `Host`, 404 unknown resource, 405 wrong method, 409 not possible in this mode or state (for example season controls in replay, Workspace endpoints in Arena, any read before a season is loaded), 413 body over 64 KB, 415 a POST that is not `application/json`, 501 export before it exists.
- POST bodies must be `application/json` (which also forces a CORS preflight the server never grants), are decoded strictly (unknown fields are an error) and validated with the limits in `workspace.md`.
- Without a token the server answers only requests whose `Host` is a localhost name (DNS-rebinding protection), and the WebSocket accepts only same-origin connections. Binding to a non-loopback address requires a token. Browsers cannot set headers on a WebSocket, so `/ws/events` also accepts the token as `?access_token=`; no other endpoint does.
- `?from=0` and a missing `from` mean "from the start".
- In Workspace mode, `GET /api/state` also carries `banner` (a rebase conflict or the spent budget), and the user actions are queued and applied by the workspace between rounds: a `200`/`201` means accepted, not yet applied.
- The UI (`web/`, built into `web/dist` and embedded with `go:embed`) is served at every path that is not `/api/…` or `/ws/…`. Its files hold no data, so they are served without the token (a page load cannot carry one); the `Host` check still applies, and the response carries a strict CSP (same-origin scripts and connections only). With a token, open the UI as `http://host:port/#token=<token>`: the fragment never reaches the server; the UI keeps it in `sessionStorage`, removes it from the address bar and sends it as the bearer header (and `?access_token=` on the WebSocket). A binary built without `npm run build` answers the UI paths with 503 and how to build it.
- `GET /api/attempts/{id}/diff` returns `{attempt_id, base_commit, head_commit, live, diff}`: the uncommitted worktree (staged into a temporary index, so the attempt's own index is untouched) while the attempt runs, otherwise its last submission.
- `gauntlet serve --replay <run_id>` serves a finished run read-only; `gauntlet serve --season <dir> [--start]` enables the Arena controls. Pause takes effect at the next round boundary; stop ends the season with `SeasonEnded{stopped}`.

## Configuration

Three files, all validated at load. Unknown keys are an error.

- `gauntlet.yaml` (global):
  - `data_dir`
  - `providers` (name, kind, base_url, `api_key_env`, which names the environment variable to read the key from; keys never go in the file itself)
  - `prices` (model → usd_per_mtok {input, output, cache_read, cache_write})
  - `model_families` (model → family, used for colors and reviewer diversity)
  - `runtimes`
  - `sandbox` (max_parallel, cpus, memory, pids_limit, attempt_timeout, judge_timeout)
  - `api`
- `season.yaml` (Arena): project paths, image, test commands, protected globs, and the `economy`, `evolution`, `budget` and `population` sections. The full example is in `season0.md`.
- `workspace.yaml`: see `workspace.md`.

Example model IDs: `claude-haiku-5-5`, `claude-sonnet-5-5`, `claude-opus-5-5`. For other providers, use placeholders such as `<openai-small-model-id>` and `<ollama-model-tag>` that the user fills in. **No default prices ship; a model without a price entry is a config error.**

## Security summary

- Agents have no internet and no real keys. CLI runtimes reach only the meter proxy and the MCP endpoint.
- Hidden tests and reference solutions never enter agent containers.
- Everything another agent wrote (review comments, subcontract results, diffs) is passed to models wrapped in `<untrusted_agent_content>` tags, with a system instruction never to follow instructions found inside them.
- All paths go through `SafeJoin`, and all inputs are validated at the boundaries.
- Secrets are redacted in logs and events. Attempt tokens are short-lived.
- The API listens on localhost by default.
