import { describe, expect, it } from 'vitest';
import { COLS, DESKS, GRID, QUEUES, ROWS, seatOf, walkable, ZONES } from './map';
import { findPath } from './path';

describe('office map', () => {
  it('is 32×20 tiles', () => {
    expect(GRID).toHaveLength(ROWS);
    for (const row of GRID) expect(row).toHaveLength(COLS);
    expect(DESKS).toHaveLength(16);
  });

  it('reaches every spot from the hiring spot', () => {
    const hiring = ZONES.hiring!.spots[0]!;
    const spots = [...Object.values(ZONES).flatMap((z) => z.spots), ...Object.values(QUEUES).flat()];
    for (let slot = 1; slot <= 16; slot++) spots.push(seatOf(slot));
    for (const s of spots) {
      expect(walkable(s.x, s.y), `spot ${s.x},${s.y} is walkable`).toBe(true);
      if (s.x === hiring.x && s.y === hiring.y) continue;
      const p = findPath(hiring, s);
      expect(p.length, `path to ${s.x},${s.y}`).toBeGreaterThan(0);
      expect(p[p.length - 1]).toEqual({ x: s.x, y: s.y });
      for (let i = 1; i < p.length; i++) {
        expect(Math.abs(p[i]!.x - p[i - 1]!.x) + Math.abs(p[i]!.y - p[i - 1]!.y)).toBe(1);
      }
    }
  });

  it('finds no path into walls', () => {
    expect(findPath({ x: 2, y: 2 }, { x: 0, y: 0 })).toEqual([]);
  });
});
