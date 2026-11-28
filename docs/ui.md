# UI

A single-page web app served by `gauntlet serve` (embedded build). The office canvas shows what is happening. The panels show the exact numbers. Everything is derived from the event stream (`WS /ws/events`).

## Layout

```
┌──────────────────────────────────────────────────────────────────────────────┐
│ Top bar: season · mode · generation 3 · round 7 · spend $4.12 / $25.00 · ▶ ❚❚ speed │
├───────────────────────────────────────────────────┬──────────────────────────┤
│                                                   │ Tabs: Agent | Tickets |  │
│              OFFICE CANVAS (PixiJS)               │ Leaderboard | Generations│
│                                                   │ | Lineage                │
│                                                   │                          │
├───────────────────────────────────────────────────┴──────────────────────────┤
│ Command bar (workspace): "Ask the office…" ⏎   |  Replay scrubber (replay mode)  │
└──────────────────────────────────────────────────────────────────────────────┘
```

- The panels column is resizable; the canvas scales to fit. The minimum width is 1100px (no mobile layout).
- **Tech:** Vite, TypeScript (strict), PixiJS v8 for the canvas, Preact for the panels, uPlot for the charts. The state store is a plain TypeScript reducer over events (`applyEvent(state, event)`), shared by the canvas and the panels.

## The office map

- A tile map of 32×20 tiles, each 16×16 px, rendered at an integer scale (2× or 3×, whichever fits). It's defined in `web/src/world/map.ts` as data: tile types plus named zones.
- **Zones** (named rectangles plus one or more "spots" for agents to stand on):

| Zone | Purpose |
|---|---|
| `job_board` | Ticket cards are pinned here. Agents walk here to bid or to post subcontracts. |
| `desks` | One desk per population slot, in rows. A desk shows a small monitor that lights up while its agent is working. |
| `review_table` | The author and reviewer meet here. |
| `test_rack` | Server rack. Its lights blink during gate and regression runs, then turn green or red. |
| `bank` | A scoreboard wall showing the top 5 agents by profit and the current generation's cost per merged ticket. |
| `door` | Entrance and exit. |
| `hiring` | The spot next to the door where new hires appear. |
| `coffee` | Where idle agents wander. |

- **Art:** all original. Commit simple sprite sheets under `web/assets/` (drawn for this project or generated programmatically), and add `web/assets/LICENSE` (CC0). Don't use third-party game assets.
  - **Agent sprite:** a 16×16 body with 4-direction walk (2 frames), idle, typing and carrying-box animations. The body is tinted by model family; colors are configured in `gauntlet.yaml → model_families`, with defaults: Anthropic orange, OpenAI green, Google blue, local/other gray.
  - **Trait accessories:**
    - glasses = `planning: detailed`
    - clipboard = `test_first`
    - magnifier = `self_review`
    - small briefcase = `subcontract_policy.enabled`
  - **Name label** and **coin balance** above the head. The balance turns red when negative.
  - **Pixel icons** for thought bubbles: document (read/search), pencil (edit), gear (run/test), dots (think), list (plan), coin (bid), bug, check, cross.

## Mapping events to world state

The store keeps each agent's *logical* state, updated immediately from events. The canvas animates toward that logical state.

| Event | Logical state / what happens on screen |
|---|---|
| `AgentSpawned` | Appears at `hiring` and walks to its desk. If it has parents, thin lines briefly connect it to their desks (2 s). |
| (no activity) | `idle`: wanders between `coffee` and its desk on seeded random paths |
| `BidSubmitted` | Walks to `job_board` and shows a coin bubble with the price |
| `BidDeclined` | Shakes its head at the board, then goes back to idle |
| `AuctionResolved` | Winners take the ticket card (a card sprite in hand) and walk to their desk; the others return to idle. On a race, both winners get a "VS" badge. |
| `AttemptStarted` | `working`: the desk monitor lights up |
| `AttemptProgress` | At the desk with a bubble icon for the step kind. Typing animation for `edit`; `test` also blinks the `test_rack` lights. |
| `SubcontractPosted` | The contractor walks to `job_board` and pins a smaller card |
| `SubcontractAwarded` | The subcontractor walks to the contractor's desk (hand-off), then to its own desk to work |
| `SubcontractSettled` | Accepted: coins move from contractor to subcontractor. Rejected: a cross bubble. |
| `GateRun` | `test_rack` lights go green or red, and the author gets a check or cross bubble |
| `ReviewAssigned` | Author and reviewer walk to `review_table` |
| `ReviewSubmitted` | Approve: a handshake animation. Request changes: a speech bubble with a pencil. |
| `BugClaimVerified` | A bug sprite jumps from the author to the reviewer, and coins move author → reviewer |
| `BugClaimRejected` | The reviewer gets a cross bubble and drops a small coin |
| `MergeSucceeded` | Coins fly from `bank` to the author, with a small celebration (3 frames) |
| `AttemptFailed` | A cross bubble; the ticket card goes back to `job_board` |
| `AttemptCancelled{race_lost}` | Shrugs, drops the card |
| `EscapedBugDetected` + `BugAttributed` | A red alarm over the author's desk, a bug sprite crawls from `test_rack` to it, and coins fly from the author back to `bank` |
| `Transfer{rent}` | A tiny coin tick above the head (batched: one animation per round) |
| `AgentBankrupt` / `AgentEliminated` | Picks up a box and walks to `door`, fades out; the desk goes dark |
| `GenerationEnded` | The canvas dims and a summary card appears in the middle: generation N, completion, cost per merged ticket, escaped per merged ticket, eliminated agents, plus the change from the last generation. It stays until the next generation starts or the user dismisses it. |

**Movement:**
- A* pathfinding on walkable tiles, with speed in tiles per second. Agents queue at busy spots (`job_board` has 4 spots, `review_table` 2 per meeting).
- **Animations never block event processing.** If the animation backlog grows past 2 s, skip to the latest logical state (teleport plus a short fade).
- **Reduced motion** (a setting, and the OS `prefers-reduced-motion`) turns off walking, so agents teleport.

**Interaction:**
- Hovering over an agent shows a tooltip (name, model, balance, current step).
- Clicking an agent opens the Agent tab.
- Clicking a ticket card on the board opens the ticket detail.

## Panels

**Agent tab**
- Header: name, model chip (family color), runtime, generation born, parents (links), status.
- Balance with a sparkline over the generation (from `Transfer` events).
- Traits as readable chips; the addendum is a collapsible text block.
- Current work: ticket link, the step log (`AttemptProgress` list, newest first), tokens and cost for this attempt, and a **live diff** (`GET /api/attempts/{id}/diff`, refreshed on each `edit` step at most once every 2 s).
- Stats: all agent metrics from `economy.md`.

**Tickets tab**
- Kanban columns for the lifecycle states, collapsible. Cards show the ID, title, difficulty dots, bounty and the assigned agent avatar.
- Ticket detail:
  - description and acceptance criteria
  - bids table: agent, price, confidence, effective price, won/lost
  - attempts list, with gate results (visible and hidden counts), the review (verdict, comments, claims and how they were resolved) and the merge commit
  - for fix tickets, a link to the source bug and the original attempt

**Leaderboard tab**
- A sortable table. The group toggle switches between agent, model and lineage; the scope toggle between generation and season.
- Columns: tickets_merged, merge_rate, escaped_per_merged, bugs_caught, cost_per_merged ($), tokens_total, profit, generations_survived.
- The default sort is profit (descending). Another quick toggle sorts by "cost per merged" (ascending).

**Generations tab**
- uPlot line charts with generation on the x-axis:
  - cost per merged ticket
  - escaped bugs per merged ticket
  - completion
  - held-out pass rate
  - held-out cost per pass
- If control runs exist (loaded through `GET /api/generations?include=control`), draw evolution as solid lines and each control as dashed lines, with a legend.
- Under the charts: a population composition chart (a stacked area by model across generations).

**Lineage tab**
- A family tree with generations as rows.
  - Nodes are genomes, colored by model family and sized by fitness rank. Eliminated nodes are grayed, with the elimination reason in their tooltip.
  - Edges go from parent to child; hovering a child highlights its crossover and mutation details from `GenomeBred`.
- Clicking a node shows the genome, with an **Export** dropdown (yaml, CLAUDE.md, AGENTS.md, skill) that calls the export endpoint and downloads the file.

## Command bar (Workspace mode)

1. A text input ("Ask the office…"). Enter sends `POST /api/requests`.
2. The **draft card** appears (from `TicketDraftProposed`) with editable title, description, acceptance criteria list, difficulty (1–5) and bounty, plus **Open ticket** and **Discard** buttons. Opening it calls `/confirm`.
3. When an attempt reaches the `awaiting_user` state (see `workspace.md`):
   - a notification badge appears on the Tickets tab, and a "!" bubble over the agent
   - the ticket detail shows the diff, the test command output, and **Accept** and **Reject (reason required)** buttons
4. On a merged ticket, a **Report bug** button opens a text box, which sends `POST /api/tickets/{id}/bug`.
5. A claim the author disputed shows **Valid bug** and **Not a bug** buttons in the ticket detail (`POST /api/claims/{id}/decision`). The top bar shows the workspace's banner (a rebase conflict, the spent budget).

## Replay mode

`gauntlet serve --replay <season_id>` (or a toggle in the top bar) loads the full event log. The scrubber covers sequence 0..max.
- Speeds: 1×, 4×, 16× and 64×. Above 4×, the walking animation is skipped.
- Seeking rebuilds the state by folding events up to the target sequence. Precompute a snapshot every 500 events so seeking is fast.
- **Recording helper:** `?clip=<fromSeq>-<toSeq>` autoplays a range in a clean, full-canvas view with the panels hidden, for screen recording of demo GIFs.

## Build and acceptance

- `cd web && npm ci && npm run build` writes `web/dist`; build the UI before `go build`, which embeds it. `npm run assets` regenerates the sprite atlas, `npm test` runs the unit tests (reducer, seeking, map) and `npm run dev` serves the UI with the API proxied to `gauntlet serve` on 127.0.0.1:7420.
- The browser folds the event log with a port of `internal/proj` (`web/src/state/reducer.ts`), so every panel follows the replay scrubber; the acceptance test checks it against the API.
- In Workspace mode the UI shows an attempt as `awaiting_user` from its `ReviewSubmitted` until its `UserDecision` (there is no event for entering that state).
- `scripts/ui-acceptance.sh` is the build step 11 acceptance: it runs the fake season, serves it with `--replay`, replays it in headless Chrome at 64× and checks that every row of the table above was drawn (the director counts them in `window.__gauntlet.coverage`), that the browser's numbers match the API, that every tab, seeking and `?clip` work, and that the console has no errors.

## Performance and robustness

- Target 60 fps with 16 agents, and handle bursts of 200 events per second without stalling (apply events in batches each frame).
- On WebSocket disconnect, reconnect with backoff using `?from=<lastSeq+1>`.
- Every number shown on the canvas also appears as text in a panel. The canvas is for presentation and navigation only.
- Keyboard shortcuts: `1`–`5` switch tabs, `space` pauses or plays (in Arena and replay), `/` focuses the command bar.
