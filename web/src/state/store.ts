// Store holds the received event log, the folded state at the cursor, and
// the playback clock. Live: the cursor follows the end of the log. Replay:
// the cursor follows a virtual clock (event timestamps, long gaps capped)
// at 1×–64×, and seeking refolds from the nearest snapshot.
import type { GEvent } from './events';
import { newState, type State } from './model';
import { applyEvent } from './reducer';

export const SNAPSHOT_EVERY = 500;
/** GAP_CAP_MS caps idle gaps between events on the replay clock. */
export const GAP_CAP_MS = 1000;
/** LIVE_BATCH caps how many live events are applied per frame. */
export const LIVE_BATCH = 400;
export const SPEEDS = [1, 4, 16, 64] as const;
export type Speed = (typeof SPEEDS)[number];

/** A batch is what listeners receive after each tick: the events applied in
 * order, or reset when the state jumped (seek, catch-up) and must be redrawn. */
export interface Batch { events: GEvent[]; reset: boolean }
export type Listener = (b: Batch) => void;

export class Store {
  log: GEvent[] = [];
  private vt: number[] = [];
  state: State = newState();
  /** cursor is the number of log events folded into state. */
  cursor = 0;
  private snapshots = new Map<number, State>();
  mode: 'live' | 'replay' = 'live';
  playing = true;
  speed: Speed = 1;
  /** clip end (exclusive cursor) for ?clip, or 0 */
  stopAt = 0;
  /** events up to this cursor are folded silently (the live backlog). */
  catchUpTo = 0;
  private clock = 0;
  private listeners = new Set<Listener>();
  version = 0;

  subscribe(fn: Listener): () => void {
    this.listeners.add(fn);
    return () => this.listeners.delete(fn);
  }

  private emit(b: Batch): void {
    this.version++;
    for (const fn of this.listeners) fn(b);
  }

  /** reset drops everything (a different run was loaded). */
  reset(): void {
    this.log = [];
    this.vt = [];
    this.state = newState();
    this.cursor = 0;
    this.snapshots.clear();
    this.clock = 0;
    this.catchUpTo = 0;
    this.stopAt = 0;
    this.emit({ events: [], reset: true });
  }

  get lastSeq(): number {
    return this.log.length ? this.log[this.log.length - 1]!.seq : 0;
  }

  /** ingest appends an event from the stream; duplicates are ignored. */
  ingest(e: GEvent): void {
    if (e.seq <= this.lastSeq) return;
    const prev = this.log[this.log.length - 1];
    let t = 0;
    if (prev) {
      const gap = Date.parse(e.ts) - Date.parse(prev.ts);
      t = this.vt[this.vt.length - 1]! + Math.min(GAP_CAP_MS, Math.max(0, Number.isFinite(gap) ? gap : 0));
    }
    this.log.push(e);
    this.vt.push(t);
  }

  private fold(e: GEvent): void {
    applyEvent(this.state, e);
    this.cursor++;
    if (this.cursor % SNAPSHOT_EVERY === 0 && !this.snapshots.has(this.cursor)) {
      this.snapshots.set(this.cursor, structuredClone(this.state));
    }
  }

  /** tick advances the cursor; dt is the frame time in ms. */
  tick(dt: number): void {
    if (this.catchUpTo > this.cursor) {
      const end = Math.min(this.catchUpTo, this.log.length);
      while (this.cursor < end) this.fold(this.log[this.cursor]!);
      if (this.cursor >= this.catchUpTo) {
        this.clock = this.vt[this.cursor - 1] ?? 0;
        this.emit({ events: [], reset: true });
      }
      return;
    }
    let end = this.cursor;
    if (this.mode === 'live') {
      end = Math.min(this.log.length, this.cursor + LIVE_BATCH);
      this.clock = this.vt[end - 1] ?? 0;
    } else if (this.playing) {
      this.clock += dt * this.speed;
      while (end < this.log.length && this.vt[end]! <= this.clock) end++;
      if (this.stopAt > 0 && end >= this.stopAt) {
        end = this.stopAt;
        this.playing = false;
      }
      if (end >= this.log.length && this.cursor >= this.log.length) this.clock = this.vt[this.log.length - 1] ?? 0;
    }
    if (end === this.cursor) return;
    const batch: GEvent[] = [];
    while (this.cursor < end) {
      const e = this.log[this.cursor]!;
      this.fold(e);
      batch.push(e);
    }
    this.emit({ events: batch, reset: false });
  }

  /** seek moves the cursor to `target` events folded (0..log.length). */
  seek(target: number): void {
    target = Math.max(0, Math.min(this.log.length, Math.floor(target)));
    if (target === this.cursor) return;
    if (target < this.cursor || target - this.cursor > SNAPSHOT_EVERY) {
      let base = 0;
      for (const k of this.snapshots.keys()) if (k <= target && k > base) base = k;
      if (target < this.cursor || base > this.cursor) {
        this.state = base > 0 ? structuredClone(this.snapshots.get(base)!) : newState();
        this.cursor = base;
      }
    }
    while (this.cursor < target) this.fold(this.log[this.cursor]!);
    this.clock = this.cursor > 0 ? this.vt[this.cursor - 1]! : 0;
    this.emit({ events: [], reset: true });
  }

  /** setMode switches between following the stream and replaying it. */
  setMode(mode: 'live' | 'replay'): void {
    this.mode = mode;
    if (mode === 'live') {
      this.playing = true;
      this.stopAt = 0;
      this.seek(this.log.length);
    }
    this.emit({ events: [], reset: false });
  }

  setPlaying(p: boolean): void {
    this.playing = p;
    if (p && this.cursor >= this.log.length && this.mode === 'replay' && this.log.length > 0 && this.state.season.ended) this.seek(0);
    this.emit({ events: [], reset: false });
  }

  setSpeed(s: Speed): void {
    this.speed = s;
    this.emit({ events: [], reset: false });
  }

  /** atEnd reports whether every received event is folded. */
  get atEnd(): boolean {
    return this.cursor >= this.log.length;
  }
}
