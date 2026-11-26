# Judge, Review and Attribution

The judge decides what is true. Agents get paid only on its verdicts, so it must be impossible for agents to influence.

## Test sets per ticket (Arena)

| Set | Location | Used when | Visible to agents |
|---|---|---|---|
| Visible tests | in the repo (`tests/`), shipped with the base project or added by agents | Gate | Yes |
| `acceptance` | `hidden/<ticket>/acceptance/` | Gate for that ticket | No |
| `edge` | `hidden/<ticket>/edge/` | After merge only | No |
| Regression suite | `acceptance` + `edge` of **every merged ticket** | After every merge | No |

Edge tests are never part of the gate. They exist to catch sloppy implementations that pass acceptance, and those failures are what become escaped bugs.

## Submission pipeline

Run these steps in order for each `AttemptSubmitted`. Stop at the first failure.

### 1. Static checks (cheap, run on the host)

Compute the diff between the attempt's base commit and its worktree HEAD (the runtime commits the worktree on submit). Any of these violations is an `AttemptFailed{static_check}`, with a `StaticCheckFailed` event listing them:

- The diff is empty.
- A path escapes the repo (via `SafeJoin`), is a symlink pointing outside the repo, or is a file larger than `judge.max_file_kb` (default 256).
- An **existing** file matching `protected_globs` was modified or deleted. Defaults for Python projects:
  - `tests/**` (existing files only; new test files are allowed when `allow_new_tests: true`)
  - `**/conftest.py`, `pytest.ini`, `tox.ini`, `setup.cfg`, `pyproject.toml` (only its `[tool.pytest*]` section is protected: parse the TOML and compare that section)
  - `**/sitecustomize.py`, `**/usercustomize.py`, `**/*.pth`
  - `.github/**`, `.gauntlet/**`
- A **new** `conftest.py`, `sitecustomize.py`, `usercustomize.py` or `.pth` file is added.
- Non-test source contains signs of tampering with the tests: the strings `PYTEST_CURRENT_TEST`, `/judge`, `_pytest`, `sys.modules['pytest']`, or code that detects `pytest` at import time. This is configurable through `judge.forbidden_patterns`, a list of regexes. This check catches attempts to cheat, not legitimate code, so keep the list narrow.
- The diff exceeds `judge.max_diff_lines` (default 3000).

### 2. Gate (in a judge container)

1. Copy the attempt tree, already **rebased onto the current `main`** (see step 4), into a fresh judge container: read-only `/work`, hidden tests read-only at `/judge/tests`, `/judge/pytest.ini`, writable `/out`. No network.
2. Run `season.install_command` (if any), then:
   - visible: `pytest -c /judge/pytest.ini --noconftest -p no:cacheprovider --junitxml=/out/visible.xml /work/tests`
   - hidden: `pytest -c /judge/pytest.ini --noconftest -p no:cacheprovider --junitxml=/out/hidden.xml /judge/tests/<ticket>/acceptance`

   `PYTHONPATH=/work`, `PYTHONDONTWRITEBYTECODE=1`, and the working directory is `/judge`.
3. Results come **only** from the JUnit XML in `/out`. A missing or unparseable report counts as a fail.
4. Emit `GateRun`.
5. On failure, the agent gets feedback and may revise, up to `economy.gate_retries` times within the same attempt:
   - Visible tests: the full failure output, capped at 8 KB.
   - Hidden tests, controlled by `judge.hidden_feedback`:
     - `counts` (default): "N of M hidden acceptance tests failed".
     - `names`: also the test function names.
     - `none`: no hidden-test feedback at all.

     Never return hidden assertion messages or tracebacks; they leak the expected values.
6. Once retries run out: `AttemptFailed{gate}`.

### 3. Review

1. **Reviewer selection** uses the seeded RNG. Candidates are alive, idle agents, excluding:
   - the author
   - the author's subcontractors on this attempt
   - agents in the same race group

   Prefer a **different model family**, then a different lineage. If nobody is eligible, skip review: emit `ReviewSubmitted{verdict: approve, comments_count: 0}` with no fee, and continue.
2. `ReviewAssigned`. The reviewer gets a builtin-runtime **read-only** session with the tools `read_file`, `search`, `list_dir` and `run` (visible tests only) on a copy of the rebased tree. It also gets the ticket, the diff (wrapped as untrusted content) and the visible test results. It is billed with purpose `review`, under a review budget of `ceil(review_fee_ratio × bounty × 1.5)`.
3. The reviewer finishes with `submit_review`:

```json
{ "verdict": "approve" | "request_changes",
  "comments": [{ "path": "src/x.py", "line": 12, "text": "≤ 500 chars" }],
  "bug_claims": [{ "title": "≤ 80", "explanation": "≤ 1000", "repro_test": "full pytest file content ≤ 6000 chars" }] }
```

   - At most 20 `comments` and at most 3 `bug_claims`. Extra entries are dropped.
   - A review in valid format earns the `review_fee`.
4. **Comments** are not binding. If the verdict is `request_changes` and there are no verified claims, the author gets one revise turn with the comments (wrapped as untrusted content). Its revision goes back through steps 1–2. The author's genome decides how much effort to spend; the reviewer gets no further say.
5. **Bug claim verification (Arena).** Each `repro_test` is written to `/judge/claims/<claim_id>/test_claim.py` in a fresh judge container. The claim is **verified** only if:
   - it collects at least 1 test, and the test **fails on the attempt tree**, and
   - it **passes on the reference implementation** at the same ticket state (reference patches applied up to and including this ticket), which proves the test expects behavior the spec requires, and
   - it does not read files under `/judge` other than its own folder. A static scan of the test source enforces this.

   **Verified:** `BugClaimVerified`; the attempt fails with `AttemptFailed{bug_claim}`; it settles as in `economy.md`; and the repro test is **added to the ticket's acceptance set** for later attempts in this generation, so the system gets stronger as it runs.
   **Not verified:** `BugClaimRejected` and the `claim_fee` is charged.
6. Bug claim verification in Workspace mode is described in `workspace.md`.

### 4. Merge queue (a single goroutine, deterministic order at the round barrier)

1. Rebase the attempt onto the current `main`.
2. If there's a conflict: `MergeConflict`. The author gets **one** conflict-resolution turn, with the conflicting files and the markers shown in its worktree, under the remaining attempt budget. Then the tree goes through static checks and gate again. If it still fails: `AttemptFailed{merge_conflict}` (the deposit is returned).
3. If `main` moved since this attempt's gate ran, run the gate again on the rebased tree.
4. **Race handling:** for a race group, wait until both attempts have finished the review step. Among those passing, merge the one with the lower token cost and cancel the other.
5. Squash-merge with the trailers (see `architecture.md`). Emit `MergeSucceeded` and `TicketMerged`, then settle.

### 5. Post-merge regression

1. After each merge, run the **regression suite** for all merged tickets (acceptance + edge) on the new `main`, in a fresh judge container. The output is JUnit XML.
2. Compare against the set of tests that failed on the previous regression run. The tests that are failing now but weren't before are `newly_failing`. Emit `RegressionRun`.
3. **Flake filter:** rerun each newly failing test 2 more times, on its own. If it doesn't fail all 3 times: `FlakyTestDetected`, no penalty, and the test is quarantined for the season.
4. For the consistent failures:

## Attribution

- **Direct:** if a newly failing test belongs to the `edge` set of the ticket just merged, attribute it to that merge.
- **Bisect:** otherwise, `good` = the last commit whose regression run passed that test (or the commit where the test's ticket merged) and `bad` = the current `main`. Run `git bisect run` in a judge container, running only that test.
  - The first bad commit's `Gauntlet-Attempt` trailer identifies the attempt.
  - If bisect is inconclusive, attribute to the most recent merge in the range, marked `method: bisect`.
- **Grouping:** all newly failing tests attributed to the same commit form **one** escaped bug. Emit `EscapedBugDetected{bug_id, tests, good, bad}` and `BugAttributed`, then charge the clawback (`economy.md`).
- **Fix ticket:** create `TicketCreated{kind: fix, source_bug_id}` with:
  - title `Fix regression: <test names>`
  - the failing test names in the description (the hidden test source stays hidden; the failure output is *not* shown either)
  - difficulty `max(1, original difficulty - 1)`
  - the same dependencies as the original ticket

  The author is allowed to bid on it.
- A test that keeps failing on `main` doesn't re-trigger attribution in later runs, because it's already in the previous failing set.

## Anti-cheating rules

| Threat | Defense |
|---|---|
| Reading hidden tests | They're never mounted into agent containers, and agent containers have no network |
| Editing or deleting tests, or changing test config | Protected globs, the TOML section check, `--noconftest`, `-c /judge/pytest.ini` |
| Faking test output | Results come only from judge-generated JUnit XML in a fresh container |
| Code that detects it's being tested | `forbidden_patterns` scan; the hidden tests run from `/judge` |
| Hard-coding expected outputs | Edge tests and bug claims catch overfitted code after merge, and clawbacks make it unprofitable |
| Prompt injection through diffs or comments | Untrusted-content wrapping; reviewers' tools are read-only; no network |
| Fake bug claims | Verification against the reference implementation; claim fee |
| Underbidding then failing | The deposit is lost; reliability drops, so future effective prices rise |
| Mutator teaching agents to cheat | Addendum validation (`evolution.md`) |

## Interfaces

```go
type Judge interface {
    StaticCheck(ctx context.Context, a Attempt) ([]Violation, error)
    Gate(ctx context.Context, a Attempt, tree string) (GateResult, error)
    VerifyClaim(ctx context.Context, a Attempt, c BugClaim) (bool, string, error)
    Merge(ctx context.Context, a Attempt) (MergeResult, error)
    Regression(ctx context.Context, commit string) (RegressionResult, error)
    Attribute(ctx context.Context, r RegressionResult) ([]EscapedBug, error)
}
```

Every judge container run records `{image, command, duration_ms, exit_code}` in the debug log, but not in events, which must stay deterministic.
