# Season 0: Fixture and Experiment

Season 0 is the first real run. It tests the core claim on a small project with cheap models and a strict budget, and produces the data for the launch report. The fixture also doubles as the main end-to-end test bed, together with the `fake` provider.

## Fixture project: `tally`

`tally` is a command-line expense tracker in **Python 3.12, standard library only** (`argparse`, `json`, `csv`, `datetime`, `decimal`, `pathlib`).
- Data lives in a JSON file at the path given by `--db PATH`, or the `TALLY_DB` environment variable, or `./tally.json`.
- The entry point is `python -m tally ...`, with `tally/__main__.py` calling `tally.cli.main(argv) -> int`.
- Every command writes to stdout. Errors go to stderr with exit code 2 (usage) or 1 (domain error).

### Directory layout

```
seasons/season0/
  season.yaml
  Dockerfile                 # python:3.12-slim, pinned pytest, non-root user "agent", WORKDIR /work
  judge/pytest.ini           # judge-only pytest config
  project/                   # base project → becomes the base commit
    pyproject.toml           # no [tool.pytest] section
    README.md                # product vision + command overview (agents read this)
    tally/__init__.py        # __version__ = "0.1.0"
    tally/__main__.py
    tally/cli.py             # argparse skeleton: --version, --db, subparsers registry
    tally/store.py           # load/save JSON {"version": 1, "expenses": [], "next_id": 1}
    tests/test_smoke.py      # visible: --version works, empty store round-trips
  tickets/T01.yaml … T20.yaml
  heldout/H01.yaml … H04.yaml
  hidden/<id>/acceptance/test_*.py     # 5–10 tests per ticket
  hidden/<id>/edge/test_*.py           # 3–6 tests per ticket
  reference/<id>.patch                 # applies on top of base + all earlier tickets in topo order
  reference/sloppy/<id>.patch          # for ≥ 5 tickets: passes acceptance, fails ≥ 1 edge test
```

### Ticket file format

```yaml
id: T06
title: Monthly summary by category
difficulty: 2
deps: [T02]
description: |
  Add `tally summary --month YYYY-MM` that prints total spent per category for that month, …
acceptance_criteria:
  - "Categories are sorted by total descending, then name ascending."
  - "A final line `TOTAL <amount>` is printed."
  - "Months with no expenses print `No expenses for YYYY-MM` and exit 0."
held_out: false
bounty: null        # null = difficulty × base_rate
```

Descriptions must be complete enough that a competent engineer could implement the ticket **without seeing the hidden tests**. Spell out the exact output formats in the description. Every hidden test must check only behavior the description or acceptance criteria state. This is what makes the bug claims verifiable against the reference.

### Ticket list

You (the coding agent) write the full descriptions, the tests and the reference patches. Keep the IDs, titles, difficulties and dependencies below.

| ID | Title | Diff | Deps | Behavior summary |
|---|---|---|---|---|
| T01 | Add expense | 1 | — | `add AMOUNT CATEGORY [--date YYYY-MM-DD] [--note TEXT]`. Amounts are `Decimal`, > 0, at most 2 decimal places; the date defaults to today. Prints `Added #<id>`. |
| T02 | List expenses | 1 | T01 | `list`: a fixed-width table sorted by date then id; `No expenses` when empty |
| T03 | Delete expense | 1 | T01 | `delete ID`; unknown id → exit 1 with a message |
| T04 | Edit expense | 2 | T01 | `edit ID [--amount] [--category] [--date] [--note]`, with the same validation as add |
| T05 | Filter list | 2 | T02 | `list --category C --from D --to D` (inclusive, combinable) |
| T06 | Monthly summary | 2 | T02 | `summary --month YYYY-MM`: totals per category, then a TOTAL line |
| T07 | Money formatting | 2 | T02 | All amount output: 2 decimal places, ROUND_HALF_UP, thousands separator `,`. Applies to `list` and `summary`. |
| T08 | Category registry | 3 | T01 | `category add/rename/remove`; `add` rejects unknown categories once any category is registered; rename updates existing expenses; remove fails if the category is in use |
| T09 | Budgets | 3 | T06, T08 | `budget set CATEGORY AMOUNT --month`; `add` prints a warning when that month's spending in the category goes over budget; `summary` shows the budget and the remaining amount |
| T10 | CSV export | 2 | T02 | `export --csv PATH`: header `id,date,amount,category,note`, RFC 4180 quoting |
| T11 | CSV import | 3 | T01 | `import --csv PATH`: validates every row, imports nothing if any row is invalid, and reports errors as `line N: reason` |
| T12 | Recurring expenses | 4 | T01 | `recurring add AMOUNT CATEGORY --every weekly\|monthly --start D`; `recurring materialize --until D` creates the expenses that are due, without duplicates; monthly on the 31st clamps to the last day of the month |
| T13 | Multi-currency | 4 | T06, T07 | `--currency XXX` on add; a rates file `--rates PATH` (JSON); summary converted into the base currency with Decimal math, rounding only at output |
| T14 | Search notes | 1 | T02 | `list --search TEXT`: case-insensitive substring match on notes, Unicode-safe (casefold) |
| T15 | Tags | 2 | T05 | `add --tag X` (repeatable); `list --tag X`; tags normalized to lowercase |
| T16 | Undo | 4 | T03, T04 | `undo` reverts the last mutating command (add, edit, delete, import, materialize) using a journal in the db file; repeated undo walks back further |
| T17 | Schema migration | 4 | T15 | Bump the stored format to `version: 2` (tags as a list, ids as ints); version-1 files load automatically and are migrated on the next save; unknown future versions → exit 1 |
| T18 | JSON output | 2 | T06 | `--json` on `list` and `summary` prints machine-readable output, with amounts as strings |
| T19 | Year-over-year report | 3 | T06 | `report --year YYYY`: a month × category matrix, with the change versus the previous year as a percentage (one decimal place), `n/a` when the previous value is 0 |
| T20 | Safe writes | 3 | T01 | Atomic save (write to a temp file in the same directory, then `os.replace`) and an advisory lock file; a second writer waits up to 2 s, then exits 1 |

**Held-out tickets** (`held_out: true`). They're applied on top of the full reference, and evaluation only (see `evolution.md`):

| ID | Title | Diff | Behavior summary |
|---|---|---|---|
| H01 | Split expense | 3 | `split ID CATEGORY=AMOUNT ...`: the amounts must add up exactly to the original; this replaces it with N expenses |
| H02 | Stats command | 2 | `stats --category C`: count, mean and median (Decimal, ROUND_HALF_UP) |
| H03 | Bank CSV mapping | 4 | `import --csv PATH --mapping MAP.json`: maps columns and date formats, and supports a negative-is-expense convention |
| H04 | Archive | 3 | `archive --before D --to PATH`: moves old expenses to another db file, atomically, and can be undone |

**Edge tests** must target the mistakes AI implementations typically make:
- float vs Decimal rounding
- `0.005` rounding
- leap years and the 29th–31st of a month
- empty databases
- Unicode notes and categories
- negative or zero amounts
- inclusive date boundaries
- duplicate IDs after delete
- CSV quoting of commas and quotes
- idempotent materialize
- undo after import

### Validator: `gauntlet season validate seasons/season0`

It must check all of the following and exit non-zero with a clear report if anything fails:
1. `season.yaml` and every ticket file pass schema validation. Ticket dependencies form a DAG, and every dependency ID exists.
2. On the base project, the visible tests pass.
3. For each ticket, in topological order, on the state before its patch:
   - at least 1 of its acceptance tests fails, and at least 1 of its edge tests fails or errors
   - after applying `reference/<id>.patch`, its acceptance and edge tests and **every earlier ticket's** acceptance and edge tests pass
   - the visible tests still pass
4. Each `reference/sloppy/<id>.patch`, applied in place of the real reference, passes acceptance and fails at least 1 edge test.
5. Each held-out ticket fails before its reference patch and passes after it, on top of the full reference.
6. No file under `hidden/`, `reference/` or `judge/` is reachable from `project/`, and `project/` doesn't match any of the protected-glob violations.
7. All tests pass when run inside the season image, using the exact judge commands from `judge.md`.

## `season.yaml`

```yaml
name: season0
mode: arena
project_dir: project
tickets_dir: tickets
heldout_dir: heldout
hidden_dir: hidden
reference_dir: reference
image: { dockerfile: Dockerfile }
install_command: null
visible_test_command: "pytest -c /judge/pytest.ini --noconftest -p no:cacheprovider --junitxml=/out/visible.xml /work/tests"
test_command_patterns: ["pytest", "python -m pytest"]
protected_globs: ["tests/**", "**/conftest.py", "pytest.ini", "tox.ini", "setup.cfg",
                  "**/sitecustomize.py", "**/usercustomize.py", "**/*.pth", ".github/**"]
allow_new_tests: true
judge: { hidden_feedback: counts, max_file_kb: 256, max_diff_lines: 3000 }
seed: 1
budget:
  max_usd: 25.00            # hard cap for the whole run, enforced by the meter
  attempt_max_usd: 0.50     # extra per-attempt ceiling on top of the economy-derived budget
economy:
  starting_balance: 20000
  base_rate: 4000
  # other keys: defaults from economy.md
evolution:
  generations: 3
  max_rounds_per_generation: 30
  elite_count: 1
  eliminate_per_generation: 2
  tournament_k: 3
  p_mutate: 0.25
  p_model_mutate: 0.10
  p_prompt_mutate: 0.5
  p_prompt_crossover: 0.3
  max_addendum_chars: 1500
  heldout_every: 1
  mutator_model: claude-haiku-5-5
  model_pool: [claude-haiku-5-5, <openai-small-model-id>, <ollama-model-tag>]
population:
  size: 8
  seeds:
    - { model: claude-haiku-5-5 }
    - { model: <openai-small-model-id> }
    - { model: <ollama-model-tag> }
    - { model: claude-haiku-5-5, traits: { planning: detailed, self_review: true } }
```

A `season0.fake.yaml` variant uses the `fake-good`, `fake-sloppy`, `fake-bad`, `fake-cheater` and `fake-broke` models. Its own `prices` section gives each fake model a nominal price (for example $1 per million tokens for input and output), so the economy behaves realistically. Set `budget.max_usd` high enough for the run to finish (for example 1000.00); no real money is involved. CI uses this file.

## CLI commands for the experiment

| Command | Behavior |
|---|---|
| `gauntlet season validate <dir>` | Runs the validator above |
| `gauntlet season calibrate <dir> [--model M] [--tickets N]` | Runs `builtin` attempts with the default genome on N tickets (default 5), outside the market. It reports the median cost per attempt for each model and suggests `base_rate` and `starting_balance` values, chosen so that a median-cost agent makes a profit of about 30% of the bounty. Nothing is written to config. |
| `gauntlet season run <dir> [--seed N] [--control respawn\|static] [--config season.yaml]` | Runs a season; prints the run ID |
| `gauntlet season run <dir> --seeds 1,2,3` | Runs one season per seed, one after another; prints the run IDs |
| `gauntlet report <run_id> [--compare <run_id>...] --out <dir>` | Writes the report files (below) |
| `gauntlet export --genome <id> --format <f>` | See `evolution.md` |
| `gauntlet serve [--replay <run_id>]` | UI |

## Experiment protocol (what the README documents for users)

1. `gauntlet season validate seasons/season0`
2. `gauntlet season run seasons/season0 --config season0.fake.yaml`: must complete. Running it twice must produce identical event-log hashes.
3. `gauntlet season calibrate seasons/season0`, then adjust the economy values in `season.yaml` if needed.
4. Evolution run: `gauntlet season run seasons/season0 --seeds 1,2,3`
5. Control runs: `gauntlet season run seasons/season0 --seeds 1,2,3 --control respawn`
6. `gauntlet report <evolution runs…> --compare <control runs…> --out reports/season0`

## Report output (`gauntlet report`)

| File | Contents |
|---|---|
| `generations.csv` | Run ID, seed, arm (`evolution`/`respawn`/`static`), generation, then every `GenerationStats` field |
| `agents.csv` | One row per agent per generation: every agent metric from `economy.md`, plus the genome ID, model and lineage root |
| `models.csv` | Metrics aggregated per model per arm |
| `lineage.json` | The lineage DAG for each run |
| `bugs.csv` | Every escaped bug: ticket, attempt, agent, model, tests, attribution method |
| `report.md` | Readable summary (below) |
| `charts/*.json` | Chart-ready series (for the UI and for the launch write-up) |

**`report.md` must contain:**
- The setup: models, population size, generations, seeds, economy values and total cost.
- A headline table per arm: cost per merged ticket, escaped bugs per merged ticket, completion and held-out pass rate, for generation 1 and the last generation. Each value is shown as the mean across seeds, with the min–max range, plus the relative change.
- **Evolution vs control:** the difference in the last generation's metrics.
- A plain-language verdict chosen from fixed rules:
  - "improved" if evolution's last-generation cost per merged ticket **and** escaped bugs per merged ticket are both lower than in generation 1 **and** lower than the respawn control, for the mean and for at least 2 of 3 seeds
  - "mixed" if only some of those conditions hold
  - "no improvement" if none hold

  The report doesn't soften this verdict.
- Caveats, written automatically: the number of seeds, the number of tickets, and whether the model pool included only small models.
- The best genome for each arm, with its exported CLAUDE.md inline.
- Highlights: the 5 biggest escaped bugs, the 5 verified bug claims, and the most profitable subcontract. Each comes with its event sequence numbers so it can be clipped in replay (`?clip=`).

Implementation notes (`internal/report`):
- Every season run saves its parsed config as `season.json` in the run directory; the setup section reads the economy values from it.
- "At least 2 of 3 seeds" generalizes to at least two thirds of the seeds, rounded up. A condition against the respawn control compares runs with the same seed. Without respawn runs those conditions do not hold, so the verdict is at most "mixed", and the caveats say so.
- "Small models only" means every model name matches a small tier (haiku, mini, nano, small, flash, lite, or a parameter count up to 99b); a pool of fake models is reported as a harness test.
- The biggest escaped bugs are ranked by the clawback they caused, then by the number of failing tests; the most profitable subcontract is the accepted one whose payment minus the subcontractor's token cost is highest. Clip ranges run from the attempt's start (bugs), the review (claims) or the posting (subcontracts) to the deciding event.
- `agents.csv` has a row for every agent alive when a generation started; `bugs.csv` lists the failing test IDs, which are visible in the report (not to agents).
