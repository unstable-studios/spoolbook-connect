// Which of Materials' tools the section draws. Materials lists every tool the
// printer hasn't switched off, and a CORE One reports eight heads whether or
// not it has a toolchanger. The host's record says which are in use.
import type { Device } from '@prusa/connect-ui/domain';

import type { ToolRow } from '../api';

type Reported = NonNullable<Device['tools']>['tools'][string];

/** The tools the printer reports, by id: null when it has switched one off. */
const reportedOf = (device: Device | undefined): Record<string, Reported> =>
  device?.tools?.tools ?? {};

/**
 * A tool is drawn when Materials has a spool on it, or the printer reports it
 * selected or loaded. With no report of the printer's tools, only the tools
 * with a spool are drawn.
 */
export const shownTools = (
  rows: readonly ToolRow[],
  device: Device | undefined,
): ToolRow[] => {
  const reported = reportedOf(device);

  return rows.filter((row) => {
    if (row.spool_id !== undefined) return true;

    const tool = reported[row.tool_id];

    return (
      tool !== undefined &&
      tool !== null &&
      (tool.active ||
        (tool.material_package_instance !== undefined &&
          tool.material_package_instance !== null))
    );
  });
};

/** One head shown, and it is the first: the printer is drawn as one extruder. */
export const singleHead = (shown: readonly ToolRow[]): boolean => {
  const heads = new Set(shown.map((row) => row.tool_id.split('.')[0]));

  return heads.size === 1 && heads.has('0') && shown.length === 1;
};

/**
 * What the record says about the tools, as text: the section reads Materials
 * again only when it changes, and not on every poll of the fleet.
 */
export const toolsKey = (device: Device | undefined): string => {
  const reported = reportedOf(device);

  return Object.keys(reported)
    .sort()
    .map((id) => {
      const tool = reported[id];
      if (tool === undefined || tool === null) return `${id}:off`;

      const m = tool.material_package_instance;
      // whole grams: the grams left follow a print without a read per poll
      const used =
        tool.consumed_weight === undefined
          ? ''
          : String(Math.round(tool.consumed_weight));

      return `${id}:${tool.active ? 'a' : ''}:${used}:${m ? JSON.stringify(m) : ''}`;
    })
    .join('|');
};
