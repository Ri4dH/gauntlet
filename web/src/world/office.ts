// Office is the PixiJS scene: the tile map, the fixtures that show state
// (desk monitors, job-board cards, test-rack lights, bank scoreboard), the
// agents layer and the effects layer. It scales the 512×320 map to the
// largest integer scale (up to 3×) that fits its host element.
// The server's CSP forbids eval; this module swaps PixiJS's generated shader
// code for precompiled functions.
import 'pixi.js/unsafe-eval';
import { Application, Container, Graphics, Sprite, Text } from 'pixi.js';
import { Effects } from './effects';
import { COLS, DESKS, GRID, ROWS, TILE, ZONES } from './map';
import { loadSprites, tex } from './sprites';

const TILE_FRAMES: Record<string, string> = {
  '.': 'floor', c: 'carpet', T: 'wall_top', W: 'wall', B: 'board', S: 'bank', D: 'door', d: 'desk', t: 'table', R: 'rack',
  K: 'coffee', k: 'counter', p: 'plant', h: 'rug',
};
const UNDER: Record<string, string> = { d: 'carpet', p: 'floor', h: 'floor' };

export const TEXT_RES = 3 * Math.min(2, window.devicePixelRatio || 1);
export type RackState = 'idle' | 'blink' | 'pass' | 'fail';

export interface BoardCard { id: string; kind: string; sub: boolean }

export class Office {
  app = new Application();
  world = new Container();
  actors = new Container();
  effects = new Effects(TEXT_RES);
  private monitors: Sprite[] = [];
  private desks: Sprite[] = [];
  private board = new Container();
  private rack = new Graphics();
  private rackState: RackState = 'idle';
  private rackTimer = 0;
  private rackClock = 0;
  private bankLines: Text[] = [];
  private dim = new Graphics();
  scale = 2;
  onTicketClick: (id: string) => void = () => {};
  onBackgroundClick: () => void = () => {};

  async init(host: HTMLElement): Promise<void> {
    await loadSprites();
    await this.app.init({ background: '#1b1e25', antialias: false, autoDensity: true, resolution: window.devicePixelRatio || 1,
      width: host.clientWidth || 800, height: host.clientHeight || 500 });
    host.appendChild(this.app.canvas);
    this.app.canvas.setAttribute('aria-label', 'Office canvas');
    this.app.stage.addChild(this.world);
    this.app.stage.eventMode = 'static';
    this.drawTiles();
    this.drawBank();
    this.world.addChild(this.board, this.rack);
    this.actors.sortableChildren = true;
    this.world.addChild(this.actors, this.effects.layer);
    this.dim.rect(0, 0, COLS * TILE, ROWS * TILE).fill({ color: 0x000000, alpha: 0.55 });
    this.dim.visible = false;
    // The dim overlay and the effects only decorate: clicks go through them.
    this.dim.eventMode = 'none';
    this.effects.layer.eventMode = 'none';
    this.world.addChild(this.dim);
    const bg = new Graphics().rect(0, 0, COLS * TILE, ROWS * TILE).fill({ color: 0, alpha: 0 });
    bg.eventMode = 'static';
    bg.on('pointertap', () => this.onBackgroundClick());
    this.world.addChildAt(bg, 0);
    const ro = new ResizeObserver(() => this.resize(host));
    ro.observe(host);
    this.resize(host);
  }

  private resize(host: HTMLElement): void {
    const w = Math.max(1, host.clientWidth), h = Math.max(1, host.clientHeight);
    this.app.renderer.resize(w, h);
    const fit = Math.min(w / (COLS * TILE), h / (ROWS * TILE));
    this.scale = Math.max(1, Math.min(3, Math.floor(fit)));
    // Below 1× the map is scaled down smoothly rather than cropped.
    const s = fit < 1 ? fit : this.scale;
    this.world.scale.set(s);
    this.world.position.set(Math.round((w - COLS * TILE * s) / 2), Math.round((h - ROWS * TILE * s) / 2));
  }

  private drawTiles(): void {
    const floor = new Container(), furniture = new Container();
    for (let y = 0; y < ROWS; y++) {
      for (let x = 0; x < COLS; x++) {
        const ch = GRID[y]![x]!;
        const under = UNDER[ch];
        if (under) floor.addChild(this.tile(under, x, y));
        const s = this.tile(TILE_FRAMES[ch] ?? 'floor', x, y);
        (under ? furniture : floor).addChild(s);
      }
    }
    for (const d of DESKS) {
      const desk = furniture.children.find((c) => c.x === d.x * TILE && c.y === d.y * TILE) as Sprite | undefined;
      if (desk) this.desks.push(desk);
      const m = this.tile('monitor_on', d.x, d.y);
      m.visible = false;
      this.monitors.push(m);
      furniture.addChild(m);
    }
    this.world.addChild(floor, furniture);
  }

  private tile(frame: string, x: number, y: number): Sprite {
    const s = new Sprite(tex(`tile_${frame}`));
    s.position.set(x * TILE, y * TILE);
    return s;
  }

  private drawBank(): void {
    const r = ZONES.bank!.rect;
    const g = new Graphics()
      .rect(r.x * TILE - 2, 1, r.w * TILE + 4, 2 * TILE - 2).fill(0xc9a227)
      .rect(r.x * TILE - 1, 2, r.w * TILE + 2, 2 * TILE - 4).fill(0x12241a);
    this.world.addChild(g);
    for (let i = 0; i < 6; i++) {
      const t = new Text({ text: '', style: { fontFamily: 'ui-monospace, Menlo, monospace', fontSize: 4, fill: i === 0 ? '#ffd75e' : '#c9f5d2' },
        resolution: TEXT_RES });
      t.position.set(r.x * TILE + 1, 2.5 + i * 4.6);
      this.bankLines.push(t);
      this.world.addChild(t);
    }
    const b = ZONES.job_board!.rect;
    const cork = new Graphics()
      .rect(b.x * TILE, 1, b.w * TILE, 2 * TILE - 3).fill(0x6e4a2a)
      .rect(b.x * TILE + 2, 3, b.w * TILE - 4, 2 * TILE - 7).fill(0xb88a55);
    this.world.addChild(cork);
  }

  /** setBank writes the scoreboard: a header and up to five rows. */
  setBank(header: string, rows: string[]): void {
    this.bankLines[0]!.text = header;
    for (let i = 1; i < 6; i++) this.bankLines[i]!.text = rows[i - 1] ?? '';
  }

  /** setBoard pins the open ticket cards on the job board. */
  setBoard(cards: BoardCard[]): void {
    this.board.removeChildren().forEach((c) => c.destroy());
    const b = ZONES.job_board!.rect;
    const perRow = 16;
    cards.slice(0, perRow * 3).forEach((c, i) => {
      const s = new Sprite(tex(c.sub ? 'fx_subcard' : 'fx_card'));
      s.position.set(b.x * TILE + 4 + (i % perRow) * 7.5, 4 + Math.floor(i / perRow) * 8.5);
      if (c.kind === 'fix') s.tint = 0xffa0a0;
      s.eventMode = 'static';
      s.cursor = 'pointer';
      s.on('pointertap', (ev) => {
        ev.stopPropagation();
        this.onTicketClick(c.id);
      });
      s.label = `card:${c.id}`;
      this.board.addChild(s);
    });
  }

  boardCardPos(i: number): { x: number; y: number } {
    const b = ZONES.job_board!.rect;
    return { x: b.x * TILE + 7 + (i % 16) * 7.5, y: 8 + Math.floor(i / 16) * 8.5 };
  }

  /** setDesk lights a desk's monitor, or darkens an empty desk. */
  setDesk(slot: number, state: 'on' | 'off' | 'dark'): void {
    const i = (Math.max(1, slot) - 1) % DESKS.length;
    const m = this.monitors[i], d = this.desks[i];
    if (m) m.visible = state === 'on';
    if (d) d.tint = state === 'dark' ? 0x5a5a66 : 0xffffff;
  }

  setRack(s: RackState, ms = 1200): void {
    this.rackState = s;
    this.rackTimer = ms;
  }

  get rackStatus(): RackState {
    return this.rackState;
  }

  setDim(on: boolean): void {
    this.dim.visible = on;
  }

  update(dt: number): void {
    this.effects.update(dt);
    this.rackClock += dt;
    if (this.rackState !== 'idle') {
      this.rackTimer -= dt;
      if (this.rackTimer <= 0) this.rackState = 'idle';
    }
    this.drawRack();
    this.actors.children.forEach((c) => { c.zIndex = c.y; });
  }

  private drawRack(): void {
    const r = ZONES.test_rack!.rect;
    const g = this.rack.clear();
    const on = Math.floor(this.rackClock / 120) % 2 === 0;
    for (let i = 0; i < r.w; i++) {
      for (let j = 0; j < 4; j++) {
        let color = 0x3a8a4a;
        if (this.rackState === 'blink') color = (i + j) % 2 === (on ? 0 : 1) ? 0xffc23c : 0x2b2f36;
        else if (this.rackState === 'pass') color = 0x52ff7a;
        else if (this.rackState === 'fail') color = on ? 0xff4a4a : 0x7a1f1f;
        else color = (i * 7 + j * 3 + Math.floor(this.rackClock / 700)) % 5 === 0 ? 0x52ff7a : 0x2f6b3a;
        g.rect(r.x * TILE + i * TILE + 11, r.y * TILE + 2 + j * 6, 2, 2).fill(color);
      }
    }
  }

  /** screenOf converts a world point to canvas pixels. */
  screenOf(x: number, y: number): { x: number; y: number } {
    return { x: this.world.x + x * this.world.scale.x, y: this.world.y + y * this.world.scale.y };
  }
}
