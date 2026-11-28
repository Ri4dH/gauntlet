# Workspace Mode

Workspace mode points the same engine at a user's own repository. The user types requests in the UI. Agents bid, build, review and compete exactly as in Arena. The user's tests and the user's decision are the judge, and the population evolves toward what works on that codebase.

Start it with `gauntlet workspace serve --config workspace.yaml`.

## Config (`workspace.yaml`)

```yaml
repo: /path/to/user/repo            # must be a git repo; validated, never modified except new branches
base_branch: main
integration_branch: gauntlet/integration
image: { dockerfile: ./gauntlet.Dockerfile }   # or { tag: "my-image:latest" }; must contain the toolchain
install_command: "pip install -e ."            # optional, run in judge containers
test_command: "pytest -q --junitxml=/out/report.xml"   # MUST write JUnit XML to /out/report.xml
test_command_patterns: ["pytest", "npm test", "go test"]
protected_globs: ["tests/**", ".github/**", "**/conftest.py"]
allow_new_tests: true
require_user_approval: true          # if false, gate pass + review approve merges automatically
budget: { max_usd: 10.00, per_request_max_usd: 1.00 }
economy: { ... }                     # same keys as economy.md
evolution: { generation_size: 10, ... }
population: { size: 6, seeds: [ ... ] }
ticket_writer_model: claude-haiku-5-5
```

## Repo safety

- Gauntlet **clones** the user's repo into `<data>/workspaces/<id>/repo` (`git clone --no-hardlinks`) and does all its work there, in its own worktrees.
- It never checks out, commits to, or resets the user's working copy. The only thing it writes to the user's repo is a new branch per accepted ticket, `gauntlet/<ticket_id>`, pushed into the user's repo through a local-path remote. If the branch already exists, the push fails; nothing is force-pushed.
- Before each round, Gauntlet fetches `base_branch` from the user's repo and rebases `integration_branch` onto it when there are no conflicts. If there's a conflict, it pauses and shows a banner in the UI.
- Code is sent only to the model providers the user configured. For fully local runs, use `openaicompat` providers pointed at Ollama, and say so clearly in the README.

## Request flow

1. **Request:** `POST /api/requests {text}` → `UserRequestReceived`. The text is validated (non-empty, ≤ 4000 chars).
2. **Ticket writer** (a system call, `purpose: ticket_writer`) gets the request, a file list (depth 3) and the README excerpt (≤ 4 KB), and returns:
   ```json
   {"title":"≤ 80","description":"≤ 3000","acceptance_criteria":["≤ 300", "..."],
    "difficulty":1-5,"bounty":int,"files_hint":["path"]}
   ```
   Validate it, then emit `TicketDraftProposed`. The default bounty is `difficulty × base_rate`, capped by `per_request_max_usd` converted to credits.
3. **Confirm:** the user edits the draft and confirms → `TicketCreated{kind: feature}`, followed by `TicketOpened` at the next round.
4. **Auction, attempt, static checks and gate** work as in `economy.md` and `judge.md`, with these differences:
   - The gate is `install_command` followed by `test_command`, run in a judge container. The result is read from `/out/report.xml`, and it must pass.
   - There are no hidden tests. So `hidden_feedback` doesn't apply, and the agent gets the full test output.
5. **Review** works as in Arena, but bug claims are verified differently (see below).
6. **User decision:**
   - If `require_user_approval` is true, the attempt enters `awaiting_user` after review. The UI shows the diff, the test output, the review, and the cost so far.
     - **Accept** → `UserDecision{accept}` → merge queue: squash-merge into `integration_branch` with trailers, then push branch `gauntlet/<ticket_id>` to the user's repo, then pay.
     - **Reject** (a reason is required) → `UserDecision{reject}`, `AttemptFailed{user_rejected}`, deposit forfeited. The ticket reopens with the user's reason added to its description as "Previous attempt rejected because: …".
   - If `require_user_approval` is false, the attempt merges once the gate has passed and the review has approved (or no claim was verified).
7. **Post-merge regression:** run `test_command` on `integration_branch`. Tests that are newly failing (compared with the previous run) go through the flake filter, then attribution by bisect over the merges since the last green run, as in `judge.md`. Penalties and fix tickets work the same way.

## Bug claims in Workspace mode

There is no reference implementation, so verification is:
1. The repro test must **fail on the attempt tree**, run with the project's test runner on that single file. Use `claim_command_template` (default: `pytest -q --junitxml=/out/claim.xml {file}`).
2. Then the **author agent** gets one short turn (billed to the author) to answer `concede` or `dispute` with a reason of 500 characters or less.
   - **Concede:** the claim is verified.
   - **Dispute:** the claim goes to the user as a card in the ticket detail ("Reviewer says X, author says Y, with the repro test"), with **Valid bug** and **Not a bug** buttons. Until the user decides, the attempt stays in `awaiting_user`.
3. If the claim is verified, settle as in `economy.md`. The repro test is shown to the user, with a button to add it to the repo as part of the accepted branch.

   - The user decides a disputed claim with `POST /api/claims/{id}/decision {"decision": "valid" | "invalid"}`. **Valid** verifies it (the attempt fails with `bug_claim` and the ticket reopens). **Invalid** rejects it and charges the reviewer the claim fee. Accepting an attempt whose claims are still undecided rejects them as not bugs.

## Implementation notes

- Requests are `R1`, `R2`, …; confirmed tickets are `W1`, `W2`, …. The `client` is minted each ticket's bounty when it is created.
- The gate runs `install_command` and `test_command` on a writable copy of the attempt's tree (`/tmp/ws` inside the judge container), because installs and test runners write files. Agents are told to run `test_command` with `/out/` replaced by `/tmp/`.
- Before the first round, the judge runs the suite on the integration branch as a **baseline**, and again after each rebase onto a new base, so tests that already fail in the user's code are never attributed to an agent.
- An attempt that waits for the user is parked across rounds: its worktree and container are released, its commits and deposit are kept. When the user accepts it, it goes through the merge queue against the current integration branch; if it no longer merges cleanly or no longer passes the gate, it fails (`merge_conflict` or `gate`) and the ticket reopens. There is no conflict-resolution turn, because the worktree is gone.
- The pushed branch `gauntlet/<ticket_id>` is the integration branch at that ticket's merge commit. A failed push (for example the branch exists) is logged and does not stop the workspace.
- Rolling generations end only when no attempt is waiting for the user; unmerged tickets carry into the next generation.
- A rebase conflict pauses the rounds and sets a banner (`GET /api/state → banner`), until `base_branch` changes again. User decisions are still accepted while paused.

## User bug reports

`POST /api/tickets/{id}/bug {text}` on a merged ticket → `UserBugReport` → `BugAttributed{method: user_report}` to the attempt that merged that ticket. The clawback works as usual, and a fix ticket is created with the user's text as its description.

## Budget

- **Season cap:** `budget.max_usd` is enforced by the meter across agent and system calls. When it's reached: `SeasonEnded{budget_cap}` and a UI banner offering to raise the cap.
- **Per request:** `per_request_max_usd` caps the bounty for that request and the total attempt budgets on its ticket, retries included.
