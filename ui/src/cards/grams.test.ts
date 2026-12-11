import { describe, expect, it } from 'vitest';

import type { LibraryRow } from '../api';
import { tally } from './grams';

const row = (
  spool: string,
  material: string,
  remaining?: number,
  finished?: string,
): LibraryRow => ({
  path: `b/f/${spool}`,
  brand: 'b',
  filament: 'f',
  spool,
  filament_name: 'F',
  brand_name: 'B',
  material,
  ...(remaining === undefined ? {} : { remaining }),
  ...(finished === undefined ? {} : { finished }),
});

describe('grams by material', () => {
  it('adds the grams left per material, most first', () => {
    const got = tally([
      row('1', 'PLA', 640),
      row('2', 'PETG', 900),
      row('3', 'PLA', 450.5),
      row('4', 'pla', 10),
    ]);

    expect(got.materials).toEqual([
      { material: 'PLA', grams: 1101, spools: 3, weighed: 3 },
      { material: 'PETG', grams: 900, spools: 1, weighed: 1 },
    ]);
    expect(got.grams).toBe(2001);
  });

  it('leaves out used-up spools, and counts unweighed ones without grams', () => {
    const got = tally([
      row('1', 'PLA', 640),
      row('2', 'PLA', 0, '2026-12-01'),
      row('3', 'ASA'),
      row('4', '', 200),
    ]);

    expect(got.materials).toEqual([
      { material: 'PLA', grams: 640, spools: 1, weighed: 1 },
      { material: '', grams: 200, spools: 1, weighed: 1 },
      { material: 'ASA', grams: 0, spools: 1, weighed: 0 },
    ]);
  });

  it('adds what the lines show, each rounded to the gram', () => {
    const got = tally([row('1', 'PLA', 0.4), row('2', 'PETG', 0.4)]);

    expect(got.materials.map((m) => m.grams)).toEqual([0, 0]);
    expect(got.grams).toBe(0);
  });

  it('counts nothing in an empty library', () => {
    expect(tally([])).toEqual({ materials: [], grams: 0 });
  });
});
