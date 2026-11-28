// Director turns events into what the office shows (docs/ui.md, "Mapping
// events to world state"). The store holds each agent's logical state; the
// director queues animations toward it, and when an actor has nothing to do
// it falls back to the behaviour of its logical state (idle agents wander).
// Every table row it renders is counted in `coverage` (used by the replay
// acceptance test).
import type { GEvent } from '../state/events';
import type { Agent, State } from '../state/model';
import type { Store } from '../state/store';
import { colorOf, type Palette } from '../state/views';
import { Actor, BACKLOG_MS, type Action } from './actor';
import { deskOf, px, QUEUES, seatOf, TILE, ZONES, type Pt, type Spot } from './map';
import { Office, TEXT_RES } from './office';
import { hashString, rng } from './path';
import { bankRows, boardCards, short, summarize, type Summary } from './readouts';
import { stepIcon } from './sprites';

export class Director {
  actors = new Map<string, Actor>();
  coverage: Record<string, number> = {};
  reducedMotion = false;
  onSummary: (s: Summary | null) => void = () => {};
  onAgentClick: (id: string) => void = () => {};
  onHover: (id: string | null, x: number, y: number) => void = () => {};
  private rand = new Map<string, () => number>();
  private meetings = new Map<string, number>(); // attempt -> meeting index
  private pendingRent = new Map<string, number>();
  /** actors that walked out; removed after the frame's updates */
  private leaving = new Set<string>();
  private boardDirty = true;
  private bankClock = 0;

  constructor(private office: Office, private store: Store, private palette: () => Palette) {}

  private get state(): State {
    return this.store.state;
  }

  /** timeScale speeds animations up with the replay speed. */
  private get timeScale(): number {
    return this.store.mode === 'replay' ? this.store.speed : 1;
  }

  private get instantWalk(): boolean {
    return this.reducedMotion || (this.store.mode === 'replay' && this.store.speed > 4);
  }

  private cover(key: string): void {
    this.coverage[key] = (this.coverage[key] ?? 0) + 1;
  }

  private posOf(a: Actor | undefined): { x: number; y: number } {
    return a ? { x: a.root.x, y: a.root.y - 6 } : { x: px(16), y: px(10) };
  }

  private deskPos(slot: number): { x: number; y: number } {
    const d = deskOf(slot);
    return { x: px(d.x), y: d.y * TILE + 2 };
  }

  private readonly bankPos = { x: px(4.5), y: 18 };
  private readonly rackPos = { x: px(27.5), y: px(4) };

  private actorFor(id: string): Actor | undefined {
    return this.actors.get(id);
  }

  private create(a: Agent, at: Pt, alpha = 1): Actor {
    const g = a.genome;
    const color = parseInt(colorOf(this.palette(), a.model).slice(1), 16) || 0x8a8a8a;
    const act = new Actor(a.id, { name: a.name, color, glasses: g.traits.planning === 'detailed', clipboard: g.traits.test_first,
      magnifier: g.traits.self_review, briefcase: g.subcontract_policy.enabled }, at, TEXT_RES, a.slot % 2 === 0);
    act.root.alpha = alpha;
    act.setBalance(a.balance);
    act.root.on('pointertap', (ev) => {
      ev.stopPropagation();
      this.onAgentClick(a.id);
    });
    act.root.on('pointerover', () => {
      const p = this.office.screenOf(act.root.x, act.root.y - 16);
      this.onHover(a.id, p.x, p.y);
    });
    act.root.on('pointerout', () => this.onHover(null, 0, 0));
    this.actors.set(a.id, act);
    this.office.actors.addChild(act.root);
    return act;
  }

  private remove(id: string): void {
    this.actors.get(id)?.destroy();
    this.actors.delete(id);
  }

  /** onBatch handles the events of one store tick. */
  onBatch(events: GEvent[], reset: boolean): void {
    if (reset) {
      this.sync();
      return;
    }
    for (const e of events) this.handle(e);
  }

  /** sync redraws the world from the logical state (after a seek or catch-up). */
  sync(): void {
    const s = this.state;
    this.office.effects.clear();
    this.meetings.clear();
    this.pendingRent.clear();
    for (const id of [...this.actors.keys()]) if (!s.agents[id]?.alive) this.remove(id);
    for (const a of Object.values(s.agents)) {
      if (!a.alive) continue;
      const act = this.actors.get(a.id) ?? this.create(a, seatOf(a.slot));
      act.queue = [];
      act.skip();
      act.hold(null);
      act.root.alpha = 1;
      act.setBalance(a.balance);
      act.setAwaiting(a.awaitingUser);
      const at = s.attempts[a.currentAttempt];
      act.setRace(!!at && at.raceGroup !== '' && (at.state === 'working' || at.state === 'submitted' || at.state === 'gating'));
      act.teleport(this.homeSpot(a), this.homeSpot(a).face);
    }
    this.syncDesks();
    this.boardDirty = true;
    const g = s.generations[s.generations.length - 1];
    this.office.setDim(!!g?.ended);
    this.onSummary(g?.ended ? summarize(this.state, g.generation) : null);
  }

  private syncDesks(): void {
    const bySlot = new Map<number, Agent>();
    for (const a of Object.values(this.state.agents)) if (a.alive || !bySlot.has(a.slot)) bySlot.set(a.slot, a);
    for (let slot = 1; slot <= 16; slot++) {
      const a = bySlot.get(slot);
      this.office.setDesk(slot, !a || !a.alive ? 'dark' : a.state === 'working' || a.state === 'subcontracting' ? 'on' : 'off');
    }
  }

  private homeSpot(a: Agent): Spot {
    switch (a.state) {
      case 'bidding': return this.boardSpot(a.id);
      case 'reviewing': return this.reviewSpotForReviewer(a.id) ?? seatOf(a.slot);
      default: return seatOf(a.slot);
    }
  }

  private boardSpot(id: string): Spot {
    const bidders = Object.values(this.state.agents).filter((x) => x.alive && x.state === 'bidding').map((x) => x.id).sort();
    const i = Math.max(0, bidders.indexOf(id));
    const spots = ZONES.job_board!.spots;
    if (i < spots.length) return spots[i]!;
    const q = QUEUES.job_board![(i - spots.length) % QUEUES.job_board!.length]!;
    return { ...q, face: 'up' };
  }

  private meetingOf(attemptId: string): number {
    let m = this.meetings.get(attemptId);
    if (m === undefined) {
      const used = new Set(this.meetings.values());
      m = used.has(0) ? (used.has(1) ? this.meetings.size : 1) : 0;
      this.meetings.set(attemptId, m);
    }
    return m;
  }

  private reviewSpots(attemptId: string): [Spot, Spot] {
    const m = this.meetingOf(attemptId);
    const spots = ZONES.review_table!.spots;
    if (m < 2) return [spots[m * 2]!, spots[m * 2 + 1]!];
    const q = QUEUES.review_table!;
    return [{ ...q[(m * 2) % q.length]!, face: 'right' }, { ...q[(m * 2 + 1) % q.length]!, face: 'right' }];
  }

  private reviewSpotForReviewer(id: string): Spot | null {
    for (const [att, ] of this.meetings) {
      if (this.state.attempts[att]?.review?.reviewerId === id) return this.reviewSpots(att)[1];
    }
    return null;
  }

  private walk(act: Actor, to: Spot): Action {
    return { kind: 'walk', to: { x: to.x, y: to.y }, face: to.face };
  }

  private handle(e: GEvent): void {
    const s = this.state;
    switch (e.type) {
      case 'AgentSpawned': {
        const a = s.agents[e.payload.agent_id];
        if (!a) break;
        this.remove(a.id);
        const act = this.create(a, ZONES.hiring!.spots[0]!, 0);
        act.enqueue({ kind: 'fade', to: 1, ms: 300 }, this.walk(act, seatOf(a.slot)));
        const parents = Object.values(s.agents).filter((p) => p.id !== a.id && e.payload.parent_genome_ids.includes(p.genomeId));
        if (parents.length) {
          this.office.effects.lines(parents.map((p) => this.deskPos(p.slot)), this.deskPos(a.slot), 2000 / this.timeScale);
          this.cover('AgentSpawned.parents');
        }
        this.office.setDesk(a.slot, 'off');
        this.cover('AgentSpawned');
        break;
      }
      case 'BidSubmitted': {
        const act = this.actorFor(e.payload.agent_id);
        if (!act) break;
        const price = e.payload.price;
        act.enqueue(this.walk(act, this.boardSpot(act.id)), { kind: 'do', fn: () => { act.say('coin', short(price)); this.cover('BidSubmitted'); } });
        break;
      }
      case 'BidDeclined': {
        const act = this.actorFor(e.payload.agent_id);
        if (!act) break;
        act.enqueue(this.walk(act, this.boardSpot(act.id)), { kind: 'do', fn: () => this.cover('BidDeclined') },
          { kind: 'anim', name: 'shake', ms: 500 });
        break;
      }
      case 'AuctionResolved': {
        const race = e.payload.race;
        for (const id of e.payload.winner_ids) {
          const act = this.actorFor(id), a = s.agents[id];
          if (!act || !a) continue;
          act.enqueue({ kind: 'do', essential: true, fn: () => { act.hold('card'); if (race) act.setRace(true); } }, this.walk(act, seatOf(a.slot)));
        }
        this.boardDirty = true;
        this.cover('AuctionResolved');
        if (race) this.cover('AuctionResolved.race');
        break;
      }
      case 'AttemptStarted': {
        const a = s.agents[e.payload.agent_id], act = this.actorFor(e.payload.agent_id);
        if (!a || !act) break;
        act.enqueue(this.walk(act, seatOf(a.slot)), { kind: 'do', essential: true, fn: () => act.hold(null) });
        this.office.setDesk(a.slot, 'on');
        this.cover('AttemptStarted');
        break;
      }
      case 'AttemptProgress': {
        const at = s.attempts[e.payload.attempt_id], act = at && this.actorFor(at.agentId);
        if (!act) break;
        act.say(stepIcon(e.payload.kind), '', 1200 / this.timeScale);
        act.typing = e.payload.kind === 'edit' || e.payload.kind === 'revise';
        if (e.payload.kind === 'test' || e.payload.kind === 'run') this.office.setRack('blink', 900 / this.timeScale);
        this.cover('AttemptProgress');
        break;
      }
      case 'SubcontractPosted': {
        const at = s.attempts[e.payload.contractor_attempt_id], a = at && s.agents[at.agentId], act = at && this.actorFor(at.agentId);
        if (!act || !a) break;
        act.enqueue(this.walk(act, this.boardSpot(act.id)), { kind: 'do', fn: () => { act.say('briefcase'); this.boardDirty = true; this.cover('SubcontractPosted'); } },
          { kind: 'wait', ms: 300 }, this.walk(act, seatOf(a.slot)));
        break;
      }
      case 'SubcontractAwarded': {
        const sub = s.subs[e.payload.sub_id], con = sub && s.attempts[sub.contractorAttemptId];
        const ca = con && s.agents[con.agentId], a = s.agents[e.payload.agent_id], act = this.actorFor(e.payload.agent_id);
        if (!act || !a || !ca) break;
        const hand = { x: seatOf(ca.slot).x + 1, y: seatOf(ca.slot).y, face: 'left' as const };
        act.enqueue(this.walk(act, hand), { kind: 'do', fn: () => { act.say('doc'); this.cover('SubcontractAwarded'); } }, { kind: 'wait', ms: 300 },
          this.walk(act, seatOf(a.slot)));
        this.boardDirty = true;
        break;
      }
      case 'SubcontractSettled': {
        const sub = s.subs[e.payload.sub_id], con = sub && s.attempts[sub.contractorAttemptId];
        const subAct = sub && this.actorFor(sub.agentId), conAct = con && this.actorFor(con.agentId);
        if (e.payload.accepted && subAct && conAct) {
          this.office.effects.coins(this.posOf(conAct), this.posOf(subAct), 4, 900 / this.timeScale);
          this.cover('SubcontractSettled.accepted');
        } else if (!e.payload.accepted && subAct) {
          subAct.say('cross');
          this.cover('SubcontractSettled.rejected');
        }
        break;
      }
      case 'GateRun': {
        const at = s.attempts[e.payload.attempt_id], act = at && this.actorFor(at.agentId);
        this.office.setRack(e.payload.passed ? 'pass' : 'fail', 1200 / this.timeScale);
        act?.say(e.payload.passed ? 'check' : 'cross');
        this.cover('GateRun');
        break;
      }
      case 'ReviewAssigned': {
        const at = s.attempts[e.payload.attempt_id], author = at && this.actorFor(at.agentId), rev = this.actorFor(e.payload.reviewer_id);
        if (!author || !rev) break;
        const [as, rs] = this.reviewSpots(e.payload.attempt_id);
        author.enqueue(this.walk(author, as));
        rev.enqueue(this.walk(rev, rs), { kind: 'do', fn: () => this.cover('ReviewAssigned') });
        break;
      }
      case 'ReviewSubmitted': {
        const at = s.attempts[e.payload.attempt_id], author = at && this.actorFor(at.agentId), rev = this.actorFor(e.payload.reviewer_id);
        if (!rev || !at) break;
        const approve = e.payload.verdict === 'approve';
        const fx: Action = { kind: 'do', fn: () => {
          rev.say(approve ? 'handshake' : 'pencil');
          this.cover(approve ? 'ReviewSubmitted.approve' : 'ReviewSubmitted.request_changes');
        } };
        rev.enqueue(fx, { kind: 'anim', name: approve ? 'handshake' : 'shake', ms: 600 },
          { kind: 'do', essential: true, fn: () => this.meetings.delete(at.id) });
        if (approve) author?.enqueue({ kind: 'anim', name: 'handshake', ms: 600 });
        break;
      }
      case 'BugClaimVerified': {
        const c = s.claims[e.payload.claim_id], at = c && s.attempts[c.attemptId];
        const author = at && this.actorFor(at.agentId), rev = c && this.actorFor(c.reviewerId);
        if (author && rev) {
          this.office.effects.jump('fx_bug_0', this.posOf(author), this.posOf(rev), 700 / this.timeScale);
          this.office.effects.coins(this.posOf(author), this.posOf(rev), 4, 900 / this.timeScale);
        }
        rev?.say('bug');
        this.cover('BugClaimVerified');
        break;
      }
      case 'BugClaimRejected': {
        const c = s.claims[e.payload.claim_id], rev = c && this.actorFor(c.reviewerId);
        if (!rev) break;
        rev.say('cross');
        this.office.effects.drop(this.posOf(rev), 700 / this.timeScale);
        this.cover('BugClaimRejected');
        break;
      }
      case 'MergeSucceeded': {
        const at = s.attempts[e.payload.attempt_id], act = at && this.actorFor(at.agentId);
        if (!act) break;
        this.office.effects.coins(this.bankPos, this.posOf(act), 6, 1000 / this.timeScale);
        this.office.effects.confetti(this.posOf(act), 600 / this.timeScale);
        act.setRace(false);
        act.enqueue({ kind: 'anim', name: 'celebrate', ms: 500 });
        this.cover('MergeSucceeded');
        break;
      }
      case 'AttemptFailed': {
        const at = s.attempts[e.payload.attempt_id], act = at && this.actorFor(at.agentId);
        if (!act) break;
        act.say('cross');
        act.setRace(false);
        act.hold(null);
        this.office.effects.jump('fx_card', this.posOf(act), this.office.boardCardPos(0), 700 / this.timeScale);
        this.boardDirty = true;
        this.cover('AttemptFailed');
        break;
      }
      case 'AttemptCancelled': {
        const at = s.attempts[e.payload.attempt_id], act = at && this.actorFor(at.agentId);
        if (!act) break;
        act.setRace(false);
        if (e.payload.reason === 'race_lost') {
          act.say('shrug');
          act.hold(null);
          const p = this.posOf(act);
          this.office.effects.jump('fx_card', p, { x: p.x + 8, y: p.y + 10 }, 500 / this.timeScale);
          act.enqueue({ kind: 'anim', name: 'shrug', ms: 600 });
          this.cover('AttemptCancelled.race_lost');
        }
        break;
      }
      case 'EscapedBugDetected':
        this.office.setRack('fail', 1500 / this.timeScale);
        this.cover('EscapedBugDetected');
        break;
      case 'BugAttributed': {
        const a = s.agents[e.payload.agent_id], act = this.actorFor(e.payload.agent_id);
        if (!a) break;
        const desk = this.deskPos(a.slot);
        this.office.effects.alarm({ x: desk.x, y: desk.y }, 2600 / this.timeScale);
        this.office.effects.crawl(this.rackPos, desk, 1600 / this.timeScale);
        this.office.effects.coins(act ? this.posOf(act) : desk, this.bankPos, 4, 1000 / this.timeScale);
        this.cover('BugAttributed');
        break;
      }
      case 'Transfer': {
        for (const acc of [e.payload.from, e.payload.to]) {
          if (!acc.startsWith('agent:')) continue;
          const id = acc.slice(6);
          this.actorFor(id)?.setBalance(s.agents[id]?.balance ?? 0);
        }
        if (e.payload.reason === 'rent' && e.payload.from.startsWith('agent:')) {
          const id = e.payload.from.slice(6);
          this.pendingRent.set(id, (this.pendingRent.get(id) ?? 0) + e.payload.amount);
        }
        break;
      }
      case 'RoundEnded': case 'RoundStarted':
        this.flushRent();
        break;
      case 'AgentBankrupt': case 'AgentEliminated': {
        const a = s.agents[e.payload.agent_id], act = this.actorFor(e.payload.agent_id);
        if (!act || !a || act.gone) break;
        act.gone = true;
        act.setRace(false);
        const door = ZONES.door!.spots[0]!;
        act.enqueue({ kind: 'do', essential: true, fn: () => act.hold('box') }, this.walk(act, door), { kind: 'fade', to: 0, ms: 400 },
          { kind: 'do', essential: true, fn: () => { this.cover('AgentEliminated'); this.leaving.add(a.id); } });
        this.office.setDesk(a.slot, 'dark');
        break;
      }
      case 'GenerationStarted':
        this.office.setDim(false);
        this.onSummary(null);
        this.boardDirty = true;
        break;
      case 'GenerationEnded':
        this.office.setDim(true);
        this.onSummary(summarize(this.state, e.payload.generation));
        this.cover('GenerationEnded');
        break;
      case 'TicketOpened': case 'TicketReopened': case 'TicketMerged': case 'TicketCreated': case 'TicketUnassignable':
        this.boardDirty = true;
        break;
    }
    if (e.type === 'ReviewSubmitted' && this.state.season.mode === 'workspace') {
      const at = s.attempts[e.payload.attempt_id];
      if (at) this.actorFor(at.agentId)?.setAwaiting(true);
    }
    if (e.type === 'UserDecision') {
      const at = s.attempts[e.payload.attempt_id];
      if (at) this.actorFor(at.agentId)?.setAwaiting(false);
    }
  }

  private flushRent(): void {
    if (this.pendingRent.size === 0) return;
    for (const [id, amount] of this.pendingRent) {
      const act = this.actorFor(id);
      if (act) this.office.effects.tick({ x: act.root.x, y: act.root.y - 20 }, `−${short(amount)}`, '#ffb3b3', 900 / this.timeScale);
    }
    this.pendingRent.clear();
    this.cover('Transfer.rent');
  }

  /** update runs every frame. */
  update(dt: number): void {
    // A paused replay freezes the office.
    const frozen = this.store.mode === 'replay' && !this.store.playing;
    const wdt = frozen ? 0 : dt * this.timeScale;
    for (const [id, act] of this.actors) {
      const a = this.state.agents[id];
      if (act.busyMs(this.instantWalk) / this.timeScale > BACKLOG_MS) act.skip();
      if (act.idle() && a && !frozen) this.behave(act, a);
      act.update(wdt, this.instantWalk);
      if (a) this.cover(`state:${a.state}`);
      if (act.walking) this.cover('walking');
    }
    for (const id of this.leaving) this.remove(id);
    this.leaving.clear();
    this.office.update(wdt);
    if (this.boardDirty) {
      this.boardDirty = false;
      this.office.setBoard(boardCards(this.state));
    }
    this.bankClock -= dt;
    if (this.bankClock <= 0) {
      this.bankClock = 250;
      const bank = bankRows(this.state);
      this.office.setBank(bank.header, bank.rows);
    }
  }

  /** behave gives an idle actor something to do from its logical state. */
  private behave(act: Actor, a: Agent): void {
    if (act.gone) return;
    const r = this.rand.get(a.id) ?? rng(hashString(a.id));
    this.rand.set(a.id, r);
    switch (a.state) {
      case 'eliminated':
        return;
      case 'working': case 'subcontracting': {
        const seat = seatOf(a.slot);
        const at = this.state.attempts[a.currentAttempt];
        const last = at?.steps[at.steps.length - 1]?.kind ?? '';
        act.typing = last === 'edit' || last === 'revise' || last === '';
        act.enqueue(this.walk(act, seat), { kind: 'wait', ms: 400 });
        return;
      }
      case 'bidding':
        act.enqueue(this.walk(act, this.boardSpot(a.id)), { kind: 'wait', ms: 400 });
        return;
      case 'reviewing': {
        const spot = this.reviewSpotForReviewer(a.id) ?? seatOf(a.slot);
        act.enqueue(this.walk(act, spot), { kind: 'wait', ms: 400 });
        return;
      }
      default: {
        act.typing = false;
        const coffee = ZONES.coffee!.spots;
        const to = r() < 0.5 ? coffee[Math.floor(r() * coffee.length)]! : seatOf(a.slot);
        act.enqueue(this.walk(act, to), { kind: 'wait', ms: 800 + Math.floor(r() * 2200) });
        this.cover('idle');
      }
    }
  }
}
