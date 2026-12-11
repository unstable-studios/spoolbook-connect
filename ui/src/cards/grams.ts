// What the grams card counts: the library's spools not used up, by material.
import type { LibraryRow } from '../api';

/** One material's line on the card. */
export interface MaterialGrams {
  /** The material as spoolbook names it, such as PLA. Empty when unnamed. */
  readonly material: string;
  /** Grams left on its spools that have a weight. */
  readonly grams: number;
  /** Its spools not used up, weighed or not. */
  readonly spools: number;
}

export interface Tally {
  /** The materials, most grams first. */
  readonly materials: readonly MaterialGrams[];
  readonly grams: number;
  readonly spools: number;
}

/**
 * Grams left by material, over the spools not used up. A spool with no weight
 * counts as a spool and adds no grams. Materials are matched however they are
 * capitalized, and named as their first spool names them.
 */
export const tally = (rows: readonly LibraryRow[]): Tally => {
  const byKey = new Map<
    string,
    { material: string; grams: number; spools: number }
  >();

  for (const row of rows) {
    if (row.finished) continue;

    const material = row.material.trim();
    const key = material.toLowerCase();
    const line = byKey.get(key) ?? { material, grams: 0, spools: 0 };
    line.grams += Math.max(row.remaining ?? 0, 0);
    line.spools += 1;
    byKey.set(key, line);
  }

  const materials = [...byKey.values()].sort(
    (a, b) =>
      b.grams - a.grams ||
      // the unnamed material last among equals
      Number(a.material === '') - Number(b.material === '') ||
      a.material.localeCompare(b.material),
  );

  return {
    materials,
    grams: materials.reduce((sum, m) => sum + m.grams, 0),
    spools: materials.reduce((sum, m) => sum + m.spools, 0),
  };
};
