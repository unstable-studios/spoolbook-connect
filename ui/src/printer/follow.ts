// Materials' changes to one printer, off the host's event stream: a tool
// whose spool or material changed, and a spool that changed, such as one
// losing filament while it prints (told once per whole gram). The host's
// record of a printer doesn't follow these, so the section reads Materials
// again on them.
import type { PrusaConnect } from '@prusa/connect';

const MATERIALS = 'com.github.aux.prusa3d.materials';
const TOOL = `${MATERIALS}.tool`;
const SPOOL = `${MATERIALS}.spool`;
const CONTINUITY_LOST = 'com.prusa.connect.stream.continuity.lost';

interface Change {
  device_id?: string;
  spool_id?: number;
}

/**
 * Calls `changed` when Materials tells of a change to a tool of `deviceId`
 * or to one of `spools()`, or when the stream lost its place, until `signal`
 * aborts. A burst of changes is one call, `wait` ms after the last.
 */
export const followTools = (
  client: Pick<PrusaConnect, 'events'>,
  deviceId: string,
  spools: () => readonly number[],
  changed: () => void,
  signal: AbortSignal,
  wait = 250,
): void => {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const soon = () => {
    clearTimeout(timer);
    timer = setTimeout(changed, wait);
  };
  signal.addEventListener('abort', () => {
    clearTimeout(timer);
  });

  // Materials' types are its own; the SDK types only the core's.
  const types = [TOOL, SPOOL, CONTINUITY_LOST] as never[];

  void (async () => {
    try {
      for await (const event of client.events({ types, signal })) {
        // the SDK types only the core's events: Materials' are read as text
        const type: string = event.type;
        const change = (event.payload ?? {}) as Change;
        if (type === TOOL && change.device_id !== deviceId) continue;
        if (
          type === SPOOL &&
          (change.spool_id === undefined || !spools().includes(change.spool_id))
        )
          continue;
        soon();
      }
    } catch {
      // The subscription reconnects by itself. One that throws anyway leaves
      // the section to the reads it makes on opening.
    }
  })();
};
