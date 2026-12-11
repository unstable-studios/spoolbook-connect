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
      { material: 'PLA', grams: 1100.5, spools: 3 },
      { material: 'PETG', grams: 900, spools: 1 },
    ]);
    expect(got.grams).toBe(2000.5);
    expect(got.spools).toBe(4);
  });

  it('leaves out used-up spools, and counts unweighed ones without grams', () => {
    const got = tally([
      row('1', 'PLA', 640),
      row('2', 'PLA', 0, '2026-12-01'),
      row('3', 'ASA'),
      row('4', '', 200),
    ]);

    expect(got.materials).toEqual([
      { material: 'PLA', grams: 640, spools: 1 },
      { material: '', grams: 200, spools: 1 },
      { material: 'ASA', grams: 0, spools: 1 },
    ]);
  });

  it('counts nothing in an empty library', () => {
    expect(tally([])).toEqual({ materials: [], grams: 0, spools: 0 });
  });
});
