// Actor is one agent on the canvas: a tinted body, trait accessories, name
// and balance labels, a thought bubble, and a queue of actions (walk, wait,
// animate, fade, callbacks) that it plays toward its logical state.
// Animations never block event processing: when an actor's queued actions
// would take more than BACKLOG_MS, it skips to the end (teleport + fade).
import { Container, Sprite, Text } from 'pixi.js';
import { px, type Dir, type Pt } from './map';
import { findPath } from './path';
import { tex, type Icon } from './sprites';

export const WALK_TPS = 4; // tiles per second
export const BACKLOG_MS = 2000;
const FRAME_MS = 160;

export type Action =
  | { kind: 'walk'; to: Pt; face?: Dir }
  | { kind: 'wait'; ms: number }
  | { kind: 'anim'; name: 'shake' | 'shrug' | 'handshake' | 'celebrate'; ms: number }
  | { kind: 'fade'; to: number; ms: number }
  | { kind: 'do'; fn: () => void; essential?: boolean };

export interface Look { name: string; color: number; glasses: boolean; clipboard: boolean; magnifier: boolean; briefcase: boolean }

const textStyle = (fill: string, size: number) => ({ fontFamily: 'ui-monospace, Menlo, monospace', fontSize: size, fill, fontWeight: '700' as const });

export class Actor {
  readonly root = new Container();
  private body = new Container();
  private base = new Sprite();
  private shirt = new Sprite();
  private glasses = new Sprite();
  private accs: Sprite[] = [];
  private held = new Sprite();
  private nameText: Text;
  private coinText: Text;
  private bubble = new Container();
  private bubbleIcon = new Sprite();
  private bubbleText: Text;
  private bubbleTTL = 0;
  private badge = new Sprite(tex('icon_vs'));
  private bang = new Sprite(tex('icon_bang'));

  tile: Pt;
  dir: Dir = 'down';
  holding: 'card' | 'box' | null = null;
  typing = false;
  gone = false;
  queue: Action[] = [];
  private current: Action | null = null;
  private elapsed = 0;
  private path: Pt[] = [];
  private stepFrom: Pt = { x: 0, y: 0 };
  private stepT = 0;
  private fadeFrom = 1;
  private animClock = 0;
  private anim: string | null = null;

  constructor(public id: string, look: Look, at: Pt, resolution: number, raised = false) {
    this.tile = { ...at };
    this.root.position.set(px(at.x), px(at.y));
    this.root.eventMode = 'static';
    this.root.cursor = 'pointer';
    for (const s of [this.base, this.shirt, this.glasses, this.held]) s.anchor.set(0.5, 1);
    this.body.position.set(0, 8);
    this.body.addChild(this.base, this.shirt, this.glasses);
    const names: [boolean, string][] = [[look.clipboard, 'acc_clipboard'], [look.magnifier, 'acc_magnifier'], [look.briefcase, 'acc_briefcase']];
    for (const [on, n] of names) {
      if (!on) continue;
      const s = new Sprite(tex(n));
      s.anchor.set(0.5, 1);
      this.accs.push(s);
      this.body.addChild(s);
    }
    this.glasses.visible = look.glasses;
    this.body.addChild(this.held);
    this.held.visible = false;
    this.shirt.tint = look.color;
    this.nameText = new Text({ text: look.name, style: textStyle('#ffffff', 5), resolution });
    this.coinText = new Text({ text: '', style: textStyle('#ffd75e', 5), resolution });
    for (const t of [this.nameText, this.coinText]) {
      t.anchor.set(0.5, 1);
      t.style.stroke = { color: '#1d1f27', width: 1.5 };
    }
    // Neighbouring desks raise every other label so that names do not overlap.
    const lift = raised ? 11 : 0;
    this.nameText.position.set(0, -16 - lift);
    this.coinText.position.set(0, -10 - lift);
    this.bubbleText = new Text({ text: '', style: textStyle('#1d1f27', 5), resolution });
    this.bubbleText.anchor.set(0.5, 0.5);
    const bg = new Sprite(tex('bubble'));
    bg.anchor.set(0.5, 1);
    this.bubbleIcon.anchor.set(0.5, 0.5);
    this.bubbleIcon.position.set(0, -8);
    this.bubbleText.position.set(0, -8);
    this.bubble.addChild(bg, this.bubbleIcon, this.bubbleText);
    this.bubble.position.set(8, -18);
    this.bubble.visible = false;
    this.badge.anchor.set(0.5, 1);
    this.badge.position.set(-9, -9);
    this.badge.visible = false;
    this.bang.anchor.set(0.5, 1);
    this.bang.position.set(-8, -16);
    this.bang.visible = false;
    this.root.addChild(this.body, this.nameText, this.coinText, this.badge, this.bang, this.bubble);
    this.refreshSprites();
  }

  setBalance(credits: number): void {
    this.coinText.text = `${credits < 0 ? '−' : ''}${Math.abs(Math.round(credits)).toLocaleString('en-US')}c`;
    this.coinText.style.fill = credits < 0 ? '#ff6b6b' : '#ffd75e';
  }

  setRace(on: boolean): void { this.badge.visible = on; }
  setAwaiting(on: boolean): void { this.bang.visible = on; }

  /** say shows a thought bubble with an icon and/or a short text. */
  say(icon: Icon | null, text = '', ms = 1400): void {
    this.bubbleIcon.visible = icon !== null;
    if (icon) this.bubbleIcon.texture = tex(`icon_${icon}`);
    this.bubbleText.text = text;
    this.bubbleText.visible = text !== '';
    if (text) {
      this.bubbleIcon.visible = false;
      this.bubbleText.style.fontSize = text.length > 4 ? 4 : 5;
    }
    this.bubble.visible = true;
    this.bubbleTTL = ms;
  }

  hold(what: 'card' | 'box' | null): void {
    this.holding = what;
    this.refreshSprites();
  }

  /** busyMs estimates how long the queued actions will take, in world
   * time; walks take no time when they are instant. */
  busyMs(instantWalk = false): number {
    let ms = 0;
    let from = this.tile;
    const all = this.current ? [this.current, ...this.queue] : this.queue;
    for (const a of all) {
      if (a.kind === 'walk') {
        if (!instantWalk) ms += ((Math.abs(a.to.x - from.x) + Math.abs(a.to.y - from.y)) / WALK_TPS) * 1000;
        from = a.to;
      } else if (a.kind === 'wait' || a.kind === 'anim' || a.kind === 'fade') ms += a.ms;
    }
    return ms - (this.current && this.current.kind !== 'walk' ? this.elapsed : 0);
  }

  enqueue(...as: Action[]): void {
    this.queue.push(...as);
  }

  /** skip drops the remaining animations: the actor jumps to where the queue
   * would have left it and fades in there. Essential callbacks still run. */
  skip(): void {
    const all = this.current ? [this.current, ...this.queue] : [...this.queue];
    this.current = null;
    this.queue = [];
    this.path = [];
    this.anim = null;
    let alpha = this.root.alpha;
    for (const a of all) {
      if (a.kind === 'walk') this.teleport(a.to, a.face);
      else if (a.kind === 'fade') alpha = a.to;
      else if (a.kind === 'do' && a.essential) a.fn();
    }
    if (alpha > 0) {
      this.root.alpha = 0.2;
      this.queue.push({ kind: 'fade', to: alpha, ms: 200 });
    } else this.root.alpha = 0;
  }

  teleport(to: Pt, face?: Dir): void {
    this.tile = { ...to };
    this.root.position.set(px(to.x), px(to.y));
    if (face) this.dir = face;
  }

  idle(): boolean {
    return !this.current && this.queue.length === 0;
  }

  /** update advances the actor by dt ms; instant walks teleport (reduced
   * motion, or replay above 4×). */
  update(dt: number, instantWalk: boolean): void {
    this.animClock += dt;
    if (this.bubbleTTL > 0) {
      this.bubbleTTL -= dt;
      if (this.bubbleTTL <= 0) this.bubble.visible = false;
    }
    let budget = dt;
    let guard = 0;
    while (budget > 0 && guard++ < 50) {
      if (!this.current) {
        const next = this.queue.shift();
        if (!next) break;
        this.begin(next, instantWalk);
        continue;
      }
      budget = this.advance(this.current, budget);
    }
    this.refreshSprites();
  }

  private begin(a: Action, instantWalk: boolean): void {
    this.current = a;
    this.elapsed = 0;
    if (a.kind === 'walk') {
      if (instantWalk) {
        this.teleport(a.to, a.face);
        this.current = null;
        return;
      }
      this.path = findPath(this.tile, a.to);
      if (this.path.length === 0 && (this.tile.x !== a.to.x || this.tile.y !== a.to.y)) this.teleport(a.to);
      this.stepFrom = { ...this.tile };
      this.stepT = 0;
    } else if (a.kind === 'anim') {
      this.anim = a.name;
    } else if (a.kind === 'fade') {
      this.fadeFrom = this.root.alpha;
    } else if (a.kind === 'do') {
      a.fn();
      this.current = null;
    }
  }

  /** advance plays the current action for up to `budget` ms and returns what is left. */
  private advance(a: Action, budget: number): number {
    if (a.kind === 'walk') {
      const next = this.path[0];
      if (!next) {
        if (a.face) this.dir = a.face;
        this.current = null;
        return budget;
      }
      this.dir = next.x > this.stepFrom.x ? 'right' : next.x < this.stepFrom.x ? 'left' : next.y > this.stepFrom.y ? 'down' : 'up';
      const stepMs = 1000 / WALK_TPS;
      const use = Math.min(budget, stepMs * (1 - this.stepT));
      this.stepT += use / stepMs;
      const t = Math.min(1, this.stepT);
      this.root.position.set(px(this.stepFrom.x + (next.x - this.stepFrom.x) * t), px(this.stepFrom.y + (next.y - this.stepFrom.y) * t));
      if (this.stepT >= 1 - 1e-6) {
        this.tile = next;
        this.stepFrom = { ...next };
        this.path.shift();
        this.stepT = 0;
      }
      return budget - use;
    }
    const total = a.kind === 'do' ? 0 : a.ms;
    const use = Math.min(budget, total - this.elapsed);
    this.elapsed += use;
    if (a.kind === 'fade') this.root.alpha = this.fadeFrom + (a.to - this.fadeFrom) * (total > 0 ? this.elapsed / total : 1);
    if (this.elapsed >= total) {
      if (a.kind === 'anim') this.anim = null;
      this.current = null;
    }
    return budget - use;
  }

  get walking(): boolean {
    return this.current?.kind === 'walk' && this.path.length > 0;
  }

  private refreshSprites(): void {
    const fr = Math.floor(this.animClock / FRAME_MS) % 2;
    let frame: string;
    if (this.walking) frame = `${this.dir}_walk_${fr}`;
    else if (this.holding === 'box') frame = `down_carry_${fr}`;
    else if (this.typing && this.dir === 'up') frame = `up_type_${fr}`;
    else if (this.dir === 'down') frame = `down_idle_${Math.floor(this.animClock / 600) % 2}`;
    else frame = `${this.dir}_walk_0`;
    this.base.texture = tex(`agent_base_${frame}`);
    this.shirt.texture = tex(`agent_shirt_${frame}`);
    const facing = frame.split('_')[0] as Dir;
    this.glasses.texture = tex(`acc_glasses_${facing === 'up' ? 'down' : facing}`);
    this.glasses.alpha = facing === 'up' ? 0 : 1;
    for (const s of this.accs) s.visible = facing !== 'up' && this.holding !== 'box';
    this.held.visible = this.holding !== null;
    if (this.holding) this.held.texture = tex(this.holding === 'box' ? 'acc_box' : 'acc_card');
    // Small procedural animations.
    let ox = 0, oy = 0, rot = 0;
    const t = this.animClock / 1000;
    if (this.anim === 'shake') ox = Math.sin(t * 40) * 1.2;
    else if (this.anim === 'shrug') oy = -Math.abs(Math.sin(t * 12)) * 1.5;
    else if (this.anim === 'celebrate') oy = -Math.abs(Math.sin(t * 14)) * 3;
    else if (this.anim === 'handshake') rot = Math.sin(t * 20) * 0.08;
    this.body.position.set(ox, 8 + oy);
    this.body.rotation = rot;
  }

  destroy(): void {
    this.root.destroy({ children: true });
  }
}
