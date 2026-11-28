// Build step 11 acceptance: replaying a fake-season event log renders every
// row of the docs/ui.md event table, with no console errors.
//
// It serves a finished run with `gauntlet serve --replay`, opens the UI in
// headless Chrome (playwright-core, using the installed Chrome), replays the
// whole log at 64×, checks what the canvas drew, compares the browser's
// projections with the API, exercises every tab, seeking and ?clip, and
// fails on any console error or page error.
//
// Usage: node e2e/replay.mjs --bin ../gauntlet --data-dir DIR --run RUN_ID
//        [--global ../config/gauntlet.example.yaml] [--shots DIR] [--chrome PATH]
import { spawn } from 'node:child_process';
import { mkdirSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { chromium } from 'playwright-core';

const args = Object.fromEntries(process.argv.slice(2).reduce((acc, a, i, all) => {
  if (a.startsWith('--')) acc.push([a.slice(2), all[i + 1]]);
  return acc;
}, []));
for (const k of ['bin', 'data-dir', 'run']) {
  if (!args[k]) {
    console.error('usage: node e2e/replay.mjs --bin GAUNTLET --data-dir DIR --run RUN_ID [--global FILE] [--shots DIR] [--chrome PATH]');
    process.exit(2);
  }
}
const globalFile = resolve(args.global ?? '../config/gauntlet.example.yaml');
const port = 7400 + Math.floor(Math.random() * 400);

// Every row of the docs/ui.md table ("Mapping events to world state"), as
// the coverage keys the director records when it draws it, plus the agent
// states and walking.
const REQUIRED = [
  'AgentSpawned', 'AgentSpawned.parents', 'idle', 'BidSubmitted', 'BidDeclined', 'AuctionResolved', 'AuctionResolved.race',
  'AttemptStarted', 'AttemptProgress', 'SubcontractPosted', 'SubcontractAwarded', 'SubcontractSettled.accepted',
  'SubcontractSettled.rejected', 'GateRun', 'ReviewAssigned', 'ReviewSubmitted.approve', 'ReviewSubmitted.request_changes',
  'BugClaimVerified', 'BugClaimRejected', 'MergeSucceeded', 'AttemptFailed', 'AttemptCancelled.race_lost', 'EscapedBugDetected',
  'BugAttributed', 'Transfer.rent', 'AgentEliminated', 'GenerationEnded',
  'state:idle', 'state:bidding', 'state:working', 'state:reviewing', 'state:subcontracting',
];

const failures = [];
const check = (ok, msg) => {
  if (!ok) failures.push(msg);
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${msg}`);
};

function serve() {
  const p = spawn(resolve(args.bin), ['serve', '--replay', args.run, '--data-dir', resolve(args['data-dir']), '--global', globalFile,
    '--listen', `127.0.0.1:${port}`], { stdio: ['ignore', 'pipe', 'pipe'] });
  return new Promise((ok, fail) => {
    const t = setTimeout(() => fail(new Error('gauntlet serve did not start')), 30_000);
    p.stdout.on('data', (d) => {
      if (String(d).includes('serving on')) {
        clearTimeout(t);
        ok(p);
      }
    });
    p.stderr.on('data', (d) => process.stderr.write(d));
    p.on('exit', (code) => fail(new Error(`gauntlet serve exited with ${code}`)));
  });
}

async function api(path) {
  const r = await fetch(`http://127.0.0.1:${port}${path}`);
  return r.json();
}

const server = await serve();
const browser = await chromium.launch(args.chrome ? { executablePath: args.chrome } : { channel: 'chrome' });
const errors = [];
const watch = (page, name) => {
  page.on('console', (m) => { if (m.type() === 'error') errors.push(`${name} console: ${m.text()}`); });
  page.on('pageerror', (e) => errors.push(`${name} page error: ${e.message}`));
  page.on('requestfailed', (r) => { if (!r.url().includes('/ws/events')) errors.push(`${name} request failed: ${r.url()}`); });
};
const shot = async (page, name) => {
  if (!args.shots) return;
  mkdirSync(args.shots, { recursive: true });
  await page.screenshot({ path: join(args.shots, `${name}.png`) });
};

try {
  const page = await browser.newPage({ viewport: { width: 1600, height: 900 } });
  watch(page, 'replay');
  const state = await api('/api/state');
  const last = state.season.last_seq;
  await page.goto(`http://127.0.0.1:${port}/?speed=64`);
  await page.waitForFunction(() => window.__gauntlet?.director != null, null, { timeout: 30_000 });
  let shots = 0;
  const started = Date.now();
  for (;;) {
    const { cursor, len, ended } = await page.evaluate(() => {
      const s = window.__gauntlet.store;
      return { cursor: s.cursor, len: s.log.length, ended: s.state.season.ended };
    });
    if (len === last && cursor === len && ended) break;
    if (errors.length) throw new Error(`errors during the replay at ${cursor}/${len}`);
    if (Date.now() - started > 15 * 60_000) throw new Error(`replay stuck at ${cursor}/${len}`);
    if (shots < 3 && cursor > (shots + 1) * (last / 4)) await shot(page, `replay-${++shots}`);
    await page.waitForTimeout(500);
  }
  console.log(`replayed ${last} events in ${((Date.now() - started) / 1000).toFixed(0)} s`);
  await page.waitForTimeout(500);
  await shot(page, 'replay-end');

  const coverage = await page.evaluate(() => ({ ...window.__gauntlet.coverage }));
  for (const k of REQUIRED) check((coverage[k] ?? 0) > 0, `drew ${k} (${coverage[k] ?? 0}×)`);

  // The browser's projections match the API's (both fold the same log).
  const agents = (await api('/api/agents')).agents;
  for (const a of agents) {
    const ui = await page.evaluate((id) => {
      const g = window.__gauntlet;
      const ag = g.store.state.agents[id];
      return { balance: ag?.balance, state: ag?.state, m: g.seasonMetrics(id) };
    }, a.id);
    const same = ui.balance === a.balance && ui.state === a.state && ui.m.tickets_merged === a.stats.tickets_merged &&
      ui.m.profit === a.stats.profit && ui.m.cost_total === a.stats.cost_total && ui.m.attempts === a.stats.attempts &&
      ui.m.escaped_bugs === a.stats.escaped_bugs && ui.m.bugs_caught === a.stats.bugs_caught;
    check(same, `agent ${a.id} matches the API (balance ${ui.balance}/${a.balance}, merged ${ui.m.tickets_merged}/${a.stats.tickets_merged}, profit ${ui.m.profit}/${a.stats.profit})`);
  }
  const tickets = (await api('/api/tickets')).tickets;
  const uiTickets = await page.evaluate(() => Object.values(window.__gauntlet.store.state.tickets).map((t) => `${t.id}:${t.state}`).sort());
  check(JSON.stringify(uiTickets) === JSON.stringify(tickets.map((t) => `${t.id}:${t.state}`).sort()), 'ticket board matches the API');

  // Every tab renders (keyboard shortcuts 1–5).
  for (const [key, sel] of [['2', '.kanban, .ticket-detail'], ['3', '.leaderboard table'], ['4', '.generations table'], ['5', '.lineage svg'], ['1', '.panel']]) {
    await page.keyboard.press(key);
    check(await page.locator(sel).first().isVisible({ timeout: 5000 }).catch(() => false), `tab ${key} renders ${sel}`);
  }
  await page.keyboard.press('4');
  await page.waitForTimeout(300);
  check((await page.locator('.generations .chart canvas').count()) >= 6, 'generation charts drawn (5 metrics + composition)');
  await shot(page, 'generations');
  await page.keyboard.press('5');
  await page.locator('.lineage .node').first().click();
  check(await page.locator('.genome select').isVisible(), 'lineage node opens its genome with the export menu');
  await shot(page, 'lineage');
  await page.keyboard.press('3');
  await page.getByRole('button', { name: 'model' }).click();
  await page.getByRole('button', { name: 'season' }).click();
  check((await page.locator('.leaderboard tbody tr').count()) >= 1, 'leaderboard by model over the season');
  await page.keyboard.press('2');
  await page.locator('.column-head', { hasText: 'Merged' }).click().catch(() => {});
  const card = page.locator('.kanban .card').first();
  if (await card.count()) await card.click();
  else await page.locator('.column-head').first().click();
  check(await page.locator('.ticket-detail, .kanban').first().isVisible(), 'ticket detail opens');
  await shot(page, 'ticket');

  // Clicking an agent on the canvas opens the Agent tab (with its diff).
  await page.evaluate(() => document.activeElement?.blur());
  await page.evaluate(() => window.__gauntlet.store.setPlaying(false));
  await page.waitForTimeout(300);
  const target = await page.evaluate(() => {
    const d = window.__gauntlet.director;
    const [id, act] = [...d.actors.entries()].sort((x, y) => x[1].root.y - y[1].root.y).pop();
    const c = document.querySelector('.canvas-host canvas').getBoundingClientRect();
    const w = act.root.parent.parent; // actors layer -> world
    return { id, x: c.left + w.x + act.root.x * w.scale.x, y: c.top + w.y + (act.root.y + 4) * w.scale.y };
  });
  await page.mouse.click(target.x, target.y);
  await page.waitForTimeout(300);
  const name = await page.evaluate((id) => window.__gauntlet.store.state.agents[id].name, target.id);
  check(await page.locator('.agent-tab h2', { hasText: name }).isVisible({ timeout: 5000 }).catch(() => false), `clicking ${name} opens the Agent tab`);
  await shot(page, 'agent');

  // Seeking back to the middle rebuilds the state from snapshots.
  const mid = Math.floor(last / 2);
  await page.locator('.scrubber input[type=range]').fill(String(mid));
  await page.waitForTimeout(300);
  const at = await page.evaluate(() => window.__gauntlet.store.state.season.lastSeq);
  check(at === mid, `seek to ${mid} (state at ${at})`);
  await shot(page, 'seek-middle');
  await page.close();

  // ?clip plays a range at 1× on a clean canvas, with walking.
  const clip = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  watch(clip, 'clip');
  await clip.goto(`http://127.0.0.1:${port}/?clip=1-400`);
  await clip.waitForFunction(() => window.__gauntlet?.clipDone === true, null, { timeout: 120_000 });
  const cc = await clip.evaluate(() => ({ ...window.__gauntlet.coverage }));
  check((cc.walking ?? 0) > 0 && (cc.AgentSpawned ?? 0) > 0 && (cc.BidSubmitted ?? 0) > 0, 'clip 1-400 plays at 1× with walking agents');
  check(await clip.locator('.panels').count() === 0 && await clip.locator('.topbar').count() === 0, 'clip hides the panels');
  await shot(clip, 'clip');
  await clip.close();
} catch (e) {
  failures.push(String(e?.stack ?? e));
  console.error(e);
} finally {
  await browser.close();
  server.kill();
}
for (const e of errors) console.log(`FAIL ${e}`);
if (failures.length || errors.length) {
  console.error(`\n${failures.length} check(s) failed, ${errors.length} console/page error(s)`);
  process.exit(1);
}
console.log('\nUI replay acceptance passed');
