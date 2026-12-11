// How the Spools page orders what it shows: Materials' spools grouped by
// filament and color, and the spoolbook spools a picker offers for one.
import type { LibraryRow, SpoolRow } from '../api';

export interface Group {
  /** Brand, material and color, folded: one group per filament color. */
  key: string;
  brand: string;
  material: string;
  colorRgba: string;
  rows: SpoolRow[];
  /** How many of its spools have no spoolbook spool yet. */
  unlinked: number;
}

const fold = (s: string | undefined): string =>
  (s ?? '').normalize('NFKD').replace(/\p{M}/gu, '').toLowerCase().trim();

/** `#rrggbb` (Materials sends `#rrggbbaa`) or undefined. */
export const hexOf = (rgba: string | undefined): string | undefined => {
  const hex = /^#([0-9a-f]{6})/i.exec(rgba ?? '')?.[1];

  return hex === undefined ? undefined : `#${hex.toLowerCase()}`;
};

/**
 * Materials' spools by filament color. Groups with a spool to link come
 * first, then by brand and material; spools by id within a group. A link
 * whose Materials spool is gone is a group of its own.
 */
export const groupRows = (spools: readonly SpoolRow[]): Group[] => {
  const groups = new Map<string, Group>();

  for (const row of spools) {
    const colorRgba = hexOf(row.color_rgba) ?? '';
    const key = [fold(row.brand_name), fold(row.material_name), colorRgba].join(
      '|',
    );
    let group = groups.get(key);
    if (!group) {
      group = {
        key,
        brand: row.brand_name ?? '',
        material: row.material_name ?? '',
        colorRgba,
        rows: [],
        unlinked: 0,
      };
      groups.set(key, group);
    }

    group.rows.push(row);
    if (!row.link && !row.archived_at) group.unlinked += 1;
  }

  const out = [...groups.values()];
  for (const g of out) g.rows.sort((a, b) => a.id - b.id);

  return out.sort(
    (a, b) =>
      Number(b.unlinked > 0) - Number(a.unlinked > 0) ||
      a.brand.localeCompare(b.brand) ||
      a.material.localeCompare(b.material) ||
      a.colorRgba.localeCompare(b.colorRgba),
  );
};

/** Distance between two `#rrggbb` colors, 0 to about 441. */
export const colorDistance = (a: string, b: string): number => {
  const channel = (h: string, i: number) => parseInt(h.slice(i, i + 2), 16);

  return Math.hypot(
    channel(a, 1) - channel(b, 1),
    channel(a, 3) - channel(b, 3),
    channel(a, 5) - channel(b, 5),
  );
};

/** Close enough to list a spoolbook color first for a Materials one. */
export const NEAR_COLOR = 60;

/**
 * The spoolbook spools a picker offers a Materials spool: not used up, not
 * linked to another spool. Spools of the same brand and a near color come
 * first, then the same brand, then the rest, each by path.
 */
export const candidates = (
  spool: SpoolRow,
  library: readonly LibraryRow[],
  linkedPaths: ReadonlySet<string>,
): LibraryRow[] => {
  const brand = fold(spool.brand_name);
  const hex = hexOf(spool.color_rgba);

  const rank = (row: LibraryRow): number => {
    const sameBrand =
      brand !== '' &&
      (fold(row.brand_name) === brand || fold(row.brand) === brand);
    const near =
      hex !== undefined &&
      (row.swatch ?? []).some((s) => {
        const other = hexOf(s);

        return other !== undefined && colorDistance(other, hex) <= NEAR_COLOR;
      });

    if (sameBrand) return near ? 0 : 1;

    return near ? 2 : 3;
  };

  return library
    .filter((row) => !row.finished && !linkedPaths.has(row.path))
    .map((row) => ({ row, rank: rank(row) }))
    .sort((a, b) => a.rank - b.rank || a.row.path.localeCompare(b.row.path))
    .map(({ row }) => row);
};

/** A picker's line for a spoolbook spool: "Prusament PLA · Galaxy Black · s1 · 640 g". */
export const describe = (
  row: LibraryRow,
  grams: (g: number) => string,
): string =>
  [
    `${row.brand_name} ${row.filament_name}`,
    row.color,
    row.spool,
    row.remaining === undefined ? undefined : grams(row.remaining),
  ]
    .filter(Boolean)
    .join(' · ');
