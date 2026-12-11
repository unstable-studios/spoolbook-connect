// How the Spools page orders what it shows: Materials' spools grouped by
// filament and color, and the spoolbook spools a picker offers for one.
import type { LibraryRow, SpoolRow } from '../api';

export interface Group {
  /** Brand, material and color, folded: one group per filament color. */
  key: string;
  /** Brand and color folded, what the picker's order depends on. */
  pickKey: string;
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
 *
 * `order` is the order of keys the page first drew. Groups it names keep
 * their place, so linking a group's last spool doesn't move it from under
 * the person; a new group goes after them.
 */
export const groupRows = (
  spools: readonly SpoolRow[],
  order: readonly string[] = [],
): Group[] => {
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
        pickKey: [fold(row.brand_name), colorRgba].join('|'),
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

  const place = new Map(order.map((key, i) => [key, i]));
  const placeOf = (g: Group) => place.get(g.key) ?? place.size;

  return out.sort(
    (a, b) =>
      placeOf(a) - placeOf(b) ||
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

/**
 * The name of a Materials color: the spoolbook color nearest it, when one is
 * near enough, else its hex.
 */
export const colorNameOf = (
  colorRgba: string,
  library: readonly LibraryRow[],
): string | undefined => {
  if (colorRgba === '') return undefined;
  let best: { name: string; d: number } | undefined;
  for (const row of library) {
    for (const s of row.swatch ?? []) {
      const hex = hexOf(s);
      if (hex === undefined || row.color === undefined) continue;
      const d = colorDistance(hex, colorRgba);
      if (d <= NEAR_COLOR && (best === undefined || d < best.d)) {
        best = { name: row.color, d };
      }
    }
  }

  return best?.name ?? colorRgba.toUpperCase();
};

/** Whether a group matches what was typed in the search box. */
export const matches = (
  group: Group,
  colorName: string | undefined,
  query: string,
): boolean => {
  const q = fold(query);
  if (q === '') return true;

  return (
    [group.brand, group.material, colorName].some((s) => fold(s).includes(q)) ||
    group.rows.some((r) => `#${String(r.id)}` === q || String(r.id) === q)
  );
};

/**
 * A group's heading: brand, material and color, each once. Materials often
 * names a material with its brand or color in it ("Panchroma Matte PLA Army
 * Red"), so a part another part already holds is left out, and a part that
 * holds an earlier one takes its place.
 */
export const titleOf = (...parts: readonly (string | undefined)[]): string => {
  const words = (s: string | undefined) => fold(s).split(/\s+/).filter(Boolean);
  // whether `inner`'s words run, in order, inside `outer`'s
  const holds = (outer: string[], inner: string[]) =>
    inner.length > 0 &&
    outer.some((_, i) => inner.every((w, k) => outer[i + k] === w));

  const out: string[] = [];
  for (const part of parts) {
    const p = words(part);
    if (p.length === 0 || out.some((o) => holds(words(o), p))) continue;
    const kept = out.filter((o) => !holds(p, words(o)));
    out.length = 0;
    out.push(...kept, part ?? '');
  }

  return out.join(' ');
};

/** A group's swatch: its colors as `#rrggbb`, and the color's name. */
export interface Swatch {
  colors: string[];
  name?: string | undefined;
}

/**
 * A group's colors. A multi-color filament has one color in Materials, or
 * none, and all of them in the library: a linked spool's own filament color
 * first, then a library color of the same brand whose name is the group's
 * material ("Panchroma Gradient Matte PLA" and "Spring" for "Panchroma
 * Gradient Matte PLA Spring"). Else the color Materials has, if any.
 */
export const swatchOf = (
  group: Group,
  library: readonly LibraryRow[],
  twinOf: (row: SpoolRow) => LibraryRow | undefined,
): Swatch => {
  const hexes = (row: LibraryRow) =>
    (row.swatch ?? []).flatMap((s) => hexOf(s) ?? []);

  const brand = fold(group.brand);
  const material = fold(group.material);
  const fromLibrary =
    group.rows.map(twinOf).find((row) => row && hexes(row).length > 0) ??
    library.find(
      (row) =>
        hexes(row).length > 0 &&
        (brand === '' ||
          fold(row.brand_name) === brand ||
          fold(row.brand) === brand) &&
        material !== '' &&
        [
          fold(`${row.filament_name} ${row.color ?? ''}`),
          fold(`${row.brand_name} ${row.filament_name} ${row.color ?? ''}`),
        ].includes(material),
    );

  if (
    fromLibrary &&
    (group.colorRgba === '' || hexes(fromLibrary).length > 1)
  ) {
    return { colors: hexes(fromLibrary), name: fromLibrary.color };
  }

  return { colors: group.colorRgba === '' ? [] : [group.colorRgba] };
};
