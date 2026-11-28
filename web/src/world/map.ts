// The office map: 32×20 tiles of 16×16 px, as data (docs/ui.md, "The office
// map"). Each character of MAP is a tile; zones are named rectangles with
// the spots agents stand on.

export const TILE = 16;
export const COLS = 32;
export const ROWS = 20;

export interface Pt { x: number; y: number }
export type Dir = 'down' | 'up' | 'left' | 'right';
export interface Spot extends Pt { face: Dir }

// Legend: T wall top · W wall face · B job board (on the wall) · S bank
// scoreboard (on the wall) · D door · . floor · c carpet · d desk ·
// t review table · R test rack · K coffee machine · k counter · p plant ·
// h hiring rug
const MAP = [
  'TTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTT',
  'TWSSSSSSWWWBBBBBBBBWWWWWWWWWWWWT',
  'T..............................T',
  'T.......................p.RRRR.T',
  'T.ccccccccc...............RRRR.T',
  'T.cdcdcdcdc....................T',
  'T.ccccccccc....................T',
  'T.ccccccccc...........tttt.....T',
  'T.cdcdcdcdc...........tttt.....T',
  'T.ccccccccc....................T',
  'T.ccccccccc....................T',
  'T.cdcdcdcdc....................T',
  'T.ccccccccc....................T',
  'T.ccccccccc.................kkKT',
  'T.cdcdcdcdc....................T',
  'T.ccccccccc....................T',
  'Tp.............................T',
  'T..............................T',
  'T................hh...........pT',
  'TTTTTTTTTTTTTTTDDTTTTTTTTTTTTTTT',
];

export const GRID: readonly string[] = MAP;

const BLOCKING = new Set(['T', 'W', 'B', 'S', 'D', 'd', 't', 'R', 'K', 'k', 'p']);

export function tileAt(x: number, y: number): string {
  return GRID[y]?.[x] ?? 'T';
}

export function walkable(x: number, y: number): boolean {
  return x >= 0 && y >= 0 && x < COLS && y < ROWS && !BLOCKING.has(tileAt(x, y));
}

export interface Zone { name: string; rect: { x: number; y: number; w: number; h: number }; spots: Spot[] }

/** Desks: one per population slot (up to 16), four to a row; the agent sits below its desk, facing it. */
export const DESKS: Pt[] = [];
for (const y of [5, 8, 11, 14]) for (const x of [3, 5, 7, 9]) DESKS.push({ x, y });

export function deskOf(slot: number): Pt {
  return DESKS[(Math.max(1, slot) - 1) % DESKS.length]!;
}

export function seatOf(slot: number): Spot {
  const d = deskOf(slot);
  return { x: d.x, y: d.y + 1, face: 'up' };
}

export const ZONES: Record<string, Zone> = {
  job_board: { name: 'job_board', rect: { x: 11, y: 1, w: 8, h: 1 },
    spots: [12, 14, 16, 18].map((x) => ({ x, y: 2, face: 'up' as Dir })) },
  desks: { name: 'desks', rect: { x: 2, y: 4, w: 9, h: 12 }, spots: DESKS.map((d) => ({ x: d.x, y: d.y + 1, face: 'up' as Dir })) },
  // Two meetings at a time: the author stands above the table, the reviewer below.
  review_table: { name: 'review_table', rect: { x: 22, y: 7, w: 4, h: 2 },
    spots: [{ x: 22, y: 6, face: 'down' }, { x: 22, y: 9, face: 'up' }, { x: 25, y: 6, face: 'down' }, { x: 25, y: 9, face: 'up' }] },
  test_rack: { name: 'test_rack', rect: { x: 26, y: 3, w: 4, h: 2 }, spots: [{ x: 27, y: 5, face: 'up' }] },
  bank: { name: 'bank', rect: { x: 2, y: 1, w: 6, h: 1 }, spots: [{ x: 4, y: 2, face: 'up' }] },
  door: { name: 'door', rect: { x: 15, y: 19, w: 2, h: 1 }, spots: [{ x: 15, y: 18, face: 'down' }, { x: 16, y: 18, face: 'down' }] },
  hiring: { name: 'hiring', rect: { x: 17, y: 18, w: 2, h: 1 }, spots: [{ x: 17, y: 18, face: 'up' }] },
  coffee: { name: 'coffee', rect: { x: 24, y: 12, w: 7, h: 6 },
    spots: [{ x: 29, y: 14, face: 'up' }, { x: 27, y: 14, face: 'up' }, { x: 25, y: 15, face: 'right' }, { x: 28, y: 16, face: 'left' },
      { x: 26, y: 17, face: 'up' }, { x: 30, y: 16, face: 'left' }, { x: 24, y: 14, face: 'right' }] },
};

/** Where queued agents wait when every spot of a zone is taken. */
export const QUEUES: Record<string, Pt[]> = {
  job_board: [13, 15, 17, 11, 19, 12, 14, 16, 18, 10, 20].map((x, i) => ({ x, y: i < 5 ? 3 : 4 })),
  review_table: [{ x: 21, y: 6 }, { x: 21, y: 9 }, { x: 26, y: 6 }, { x: 26, y: 9 }, { x: 20, y: 7 }, { x: 20, y: 8 }],
};

export const px = (t: number): number => t * TILE + TILE / 2;
