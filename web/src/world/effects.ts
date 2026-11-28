// Short-lived canvas effects: flying coins, bugs, alarms, confetti, parent
// lines, floating coin ticks and cards. Each effect owns its display objects
// and removes them when its time is up.
import { Container, Graphics, Sprite, Text } from 'pixi.js';
import { tex } from './sprites';

export interface XY { x: number; y: number }

interface Effect { age: number; ttl: number; update(t: number): void; root: Container }

const MAX_EFFECTS = 300;

export class Effects {
  readonly layer = new Container();
  private live: Effect[] = [];

  constructor(private resolution: number) {}

  get count(): number {
    return this.live.length;
  }

  private add(root: Container, ttl: number, update: (t: number) => void): boolean {
    if (this.live.length >= MAX_EFFECTS) {
      root.destroy({ children: true });
      return false;
    }
    this.layer.addChild(root);
    this.live.push({ age: 0, ttl, update, root });
    update(0);
    return true;
  }

  update(dt: number): void {
    for (const e of this.live) {
      e.age += dt;
      e.update(Math.min(1, e.age / e.ttl));
    }
    const done = this.live.filter((e) => e.age >= e.ttl);
    if (done.length === 0) return;
    this.live = this.live.filter((e) => e.age < e.ttl);
    for (const e of done) e.root.destroy({ children: true });
  }

  clear(): void {
    for (const e of this.live) e.root.destroy({ children: true });
    this.live = [];
  }

  /** coins flies n coins along an arc from a to b. */
  coins(a: XY, b: XY, n = 5, ms = 900): void {
    for (let i = 0; i < n; i++) {
      const s = new Sprite(tex('fx_coin'));
      s.anchor.set(0.5);
      const delay = (i / n) * 0.35;
      this.add(s, ms, (t) => {
        const u = Math.max(0, Math.min(1, (t - delay) / (1 - delay)));
        s.visible = t >= delay;
        s.position.set(a.x + (b.x - a.x) * u, a.y + (b.y - a.y) * u - Math.sin(u * Math.PI) * 18);
      });
    }
  }

  /** jump moves a sprite (bug, card) along an arc. */
  jump(frame: string, a: XY, b: XY, ms = 700): void {
    const s = new Sprite(tex(frame));
    s.anchor.set(0.5);
    this.add(s, ms, (t) => s.position.set(a.x + (b.x - a.x) * t, a.y + (b.y - a.y) * t - Math.sin(t * Math.PI) * 14));
  }

  /** crawl moves a bug in a straight line, two frames. */
  crawl(a: XY, b: XY, ms = 1600): void {
    const s = new Sprite(tex('fx_bug_0'));
    s.anchor.set(0.5);
    this.add(s, ms, (t) => {
      s.texture = tex(`fx_bug_${Math.floor(t * 16) % 2}`);
      s.position.set(a.x + (b.x - a.x) * t, a.y + (b.y - a.y) * t);
    });
  }

  alarm(at: XY, ms = 2600): void {
    const s = new Sprite(tex('fx_alarm_0'));
    s.anchor.set(0.5, 1);
    s.position.set(at.x, at.y);
    this.add(s, ms, (t) => { s.texture = tex(`fx_alarm_${Math.floor(t * 12) % 2}`); });
  }

  confetti(at: XY, ms = 600): void {
    const s = new Sprite(tex('fx_confetti_0'));
    s.anchor.set(0.5);
    s.position.set(at.x, at.y);
    this.add(s, ms, (t) => { s.texture = tex(`fx_confetti_${Math.min(2, Math.floor(t * 3))}`); });
  }

  /** lines draws thin lines from each parent position to a child for ms. */
  lines(from: XY[], to: XY, ms = 2000): void {
    const g = new Graphics();
    this.add(g, ms, (t) => {
      g.clear();
      for (const f of from) g.moveTo(f.x, f.y).lineTo(to.x, to.y);
      g.stroke({ width: 1, color: 0xffe08a, alpha: 1 - t * 0.8 });
    });
  }

  /** tick floats a short text up from a point (a coin tick like "−12"). */
  tick(at: XY, text: string, color = '#ffd75e', ms = 900): void {
    const s = new Text({ text, style: { fontFamily: 'ui-monospace, Menlo, monospace', fontSize: 5, fill: color, fontWeight: '700',
      stroke: { color: '#1d1f27', width: 1.5 } }, resolution: this.resolution });
    s.anchor.set(0.5, 1);
    this.add(s, ms, (t) => {
      s.position.set(at.x, at.y - t * 8);
      s.alpha = 1 - t * t;
    });
  }

  /** drop lets a single coin fall and fade. */
  drop(at: XY, ms = 700): void {
    const s = new Sprite(tex('fx_coin'));
    s.anchor.set(0.5);
    this.add(s, ms, (t) => {
      s.position.set(at.x + t * 4, at.y + t * 9);
      s.alpha = 1 - t;
    });
  }
}
