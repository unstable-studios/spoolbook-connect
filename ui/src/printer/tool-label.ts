// The name a person reads for a printer tool, as Materials names it.
import type { Translate } from '@prusa/connect-ui/i18n';

/** "Extruder" on a printer of one tool, "Tool 2" among several, "Slot 3" of an MMU. */
export const toolLabel = (
  t: Translate,
  id: string,
  single: boolean,
): string => {
  const [head = '0', slot] = id.split('.');
  if (slot !== undefined)
    return t('spoolbook.printer.slot', { n: Number(slot) + 1 });

  return single
    ? t('spoolbook.printer.extruder')
    : t('spoolbook.printer.tool', { n: Number(head) + 1 });
};
