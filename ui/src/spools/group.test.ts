import { describe, expect, it } from 'vitest';

import type { LibraryRow, SpoolRow } from '../api';
import { candidates, colorDistance, groupRows, hexOf } from './group';

const spool = (over: Partial<SpoolRow> & { id: number }): SpoolRow => ({
  uuid: `u${String(over.id)}`,
  brand_name: 'Prusament',
  material_name: 'PLA',
  color_rgba: '#3d3e3dff',
  remaining_weight_g: 500,
  ...over,
});

const lib = (path: string, over: Partial<LibraryRow> = {}): LibraryRow => {
  const [brand = '', filament = '', s = ''] = path.split('/');

  return {
    path,
    brand,
    filament,
    spool: s,
    brand_name: 'Prusament',
    filament_name: 'PLA',
    material: 'PLA',
    color: 'Galaxy Black',
    swatch: ['#3D3E3D'],
    ...over,
  };
};

describe('groupRows', () => {
  it('groups by brand, material and color, the ones to link first', () => {
    const groups = groupRows([
      spool({ id: 3, link: { brand: 'p', filament: 'pla', spool: 's3' } }),
      spool({
        id: 1,
        brand_name: 'Polymaker',
        material_name: 'PETG',
        color_rgba: '#008080ff',
      }),
      spool({ id: 2, link: { brand: 'p', filament: 'pla', spool: 's2' } }),
      spool({ id: 4, brand_name: 'prusament ', color_rgba: '#3D3E3D' }),
    ]);

    expect(
      groups.map((g) => [g.brand, g.unlinked, g.rows.map((r) => r.id)]),
    ).toEqual([
      ['Polymaker', 1, [1]],
      ['Prusament', 1, [2, 3, 4]],
    ]);
  });

  it('counts an archived spool as nothing to link', () => {
    const [group] = groupRows([
      spool({ id: 1, archived_at: '2026-12-01T00:00:00Z' }),
    ]);
    expect(group?.unlinked).toBe(0);
  });
});

describe('candidates', () => {
  it('offers the same brand and a near color first, and leaves out used up and linked spools', () => {
    const offered = candidates(
      spool({ id: 1 }),
      [
        lib('other/pla/a', { brand_name: 'Other', swatch: ['#3e3e3e'] }),
        lib('prusament/pla/white', { color: 'White', swatch: ['#ffffff'] }),
        lib('prusament/pla/s2'),
        lib('prusament/pla/s1'),
        lib('prusament/pla/used', { finished: '2026-11-01' }),
        lib('prusament/pla/taken'),
        lib('zzz/abs/x', { brand_name: 'Zzz', swatch: ['#ff0000'] }),
      ],
      new Set(['prusament/pla/taken']),
    );

    expect(offered.map((r) => r.path)).toEqual([
      'prusament/pla/s1',
      'prusament/pla/s2',
      'prusament/pla/white',
      'other/pla/a',
      'zzz/abs/x',
    ]);
  });

  it('handles a big library', () => {
    const library = Array.from({ length: 500 }, (_, i) =>
      lib(`prusament/pla/x${String(i).padStart(3, '0')}`),
    );
    expect(candidates(spool({ id: 1 }), library, new Set())).toHaveLength(500);
  });
});

describe('colors', () => {
  it('reads Materials’ #rrggbbaa and measures distance', () => {
    expect(hexOf('#3D3E3DFF')).toBe('#3d3e3d');
    expect(hexOf('')).toBeUndefined();
    expect(colorDistance('#000000', '#000000')).toBe(0);
    expect(Math.round(colorDistance('#000000', '#ffffff'))).toBe(442);
  });
});
