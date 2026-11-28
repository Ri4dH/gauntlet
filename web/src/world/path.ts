// A* pathfinding on the walkable tiles (4-neighbour, unit cost).
import { COLS, ROWS, walkable, type Pt } from './map';

const key = (x: number, y: number): number => y * COLS + x;

/** findPath returns the tiles from `from` (exclusive) to `to` (inclusive),
 * or [] when `to` is unreachable or equal to `from`. */
export function findPath(from: Pt, to: Pt): Pt[] {
  if (from.x === to.x && from.y === to.y) return [];
  if (!walkable(to.x, to.y)) return [];
  const h = (x: number, y: number) => Math.abs(x - to.x) + Math.abs(y - to.y);
  const g = new Map<number, number>([[key(from.x, from.y), 0]]);
  const came = new Map<number, number>();
  // A small binary heap of [f, tie, x, y].
  const heap: [number, number, number, number][] = [];
  let tie = 0;
  const push = (n: [number, number, number, number]) => {
    heap.push(n);
    let i = heap.length - 1;
    while (i > 0) {
      const p = (i - 1) >> 1;
      if (less(heap[p]!, heap[i]!)) break;
      [heap[p], heap[i]] = [heap[i]!, heap[p]!];
      i = p;
    }
  };
  const pop = () => {
    const top = heap[0]!;
    const last = heap.pop()!;
    if (heap.length) {
      heap[0] = last;
      let i = 0;
      for (;;) {
        const l = 2 * i + 1, r = l + 1;
        let m = i;
        if (l < heap.length && less(heap[l]!, heap[m]!)) m = l;
        if (r < heap.length && less(heap[r]!, heap[m]!)) m = r;
        if (m === i) break;
        [heap[m], heap[i]] = [heap[i]!, heap[m]!];
        i = m;
      }
    }
    return top;
  };
  push([h(from.x, from.y), tie++, from.x, from.y]);
  const closed = new Set<number>();
  while (heap.length) {
    const [, , x, y] = pop();
    const k = key(x, y);
    if (closed.has(k)) continue;
    closed.add(k);
    if (x === to.x && y === to.y) {
      const out: Pt[] = [];
      let c = k;
      while (c !== key(from.x, from.y)) {
        out.push({ x: c % COLS, y: Math.floor(c / COLS) });
        c = came.get(c)!;
      }
      return out.reverse();
    }
    for (const [dx, dy] of [[1, 0], [-1, 0], [0, 1], [0, -1]] as const) {
      const nx = x + dx, ny = y + dy;
      if (nx < 0 || ny < 0 || nx >= COLS || ny >= ROWS || !walkable(nx, ny)) continue;
      const nk = key(nx, ny);
      const ng = g.get(k)! + 1;
      if (ng < (g.get(nk) ?? Infinity)) {
        g.set(nk, ng);
        came.set(nk, k);
        push([ng + h(nx, ny), tie++, nx, ny]);
      }
    }
  }
  return [];
}

function less(a: [number, number, number, number], b: [number, number, number, number]): boolean {
  return a[0] < b[0] || (a[0] === b[0] && a[1] < b[1]);
}

/** rng is a small seeded generator (mulberry32) for idle wandering. */
export function rng(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

export function hashString(s: string): number {
  let h = 2166136261;
  for (let i = 0; i < s.length; i++) h = Math.imul(h ^ s.charCodeAt(i), 16777619);
  return h >>> 0;
}
