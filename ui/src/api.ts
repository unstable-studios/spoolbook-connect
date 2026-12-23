// The module's own routes, bound onto the client the host handed over. The
// credential is the person's session; the writes also carry the module's
// form token (GET /token), which another site can't read.
import type { ApiError } from '@prusa/connect';
import type { ModuleHost } from '@prusa/connect-ui/slots';
import {
  bind,
  type components,
  type operations,
} from 'spoolbook-connect-client';

export type SpoolRow = components['schemas']['SpoolRow'];
export type LibraryRow = components['schemas']['LibraryRow'];
export type Link = components['schemas']['Link'];
export type SpoolbookSpool = components['schemas']['SpoolbookSpool'];
export type PlanAnswer = components['schemas']['PlanAnswer'];
export type Plan = components['schemas']['Plan'];
export type PlanGroup = components['schemas']['PlanGroup'];
export type PlanAction = components['schemas']['PlanAction'];
export type Picks = components['schemas']['Picks'];
export type Job = components['schemas']['Job'];
export type Pairing = components['schemas']['Pairing'];
export type ToolRow = components['schemas']['ToolRow'];
export type Status =
  operations['read-status']['responses']['200']['content']['application/json'];

/** What the components need of the routes. A test hands in a fake. */
export interface Api {
  status(signal?: AbortSignal): Promise<Status>;
  spools(signal?: AbortSignal): Promise<SpoolRow[]>;
  library(
    signal?: AbortSignal,
  ): Promise<{ rows: LibraryRow[]; stale: boolean }>;
  link(materialsSpool: number, spool: SpoolbookSpool): Promise<void>;
  unlink(materialsSpool: number): Promise<void>;
  /** Adds a Materials spool to Spoolbook as a sync would, and links it. */
  create(materialsSpool: number): Promise<Link>;
  plan(signal?: AbortSignal): Promise<PlanAnswer>;
  picks(picks: Picks): Promise<PlanAnswer>;
  apply(): Promise<Job | null>;
  dismiss(): Promise<void>;
  job(signal?: AbortSignal): Promise<Job | null>;
  pairing(signal?: AbortSignal): Promise<Pairing>;
  pair(): Promise<Pairing>;
  cancelPairing(): Promise<void>;
  disconnect(): Promise<void>;
  tools(deviceId: string, signal?: AbortSignal): Promise<ToolRow[]>;
}

export const apiOn = (host: ModuleHost): Api => {
  const routes = bind(host.client);
  let token: string | undefined;

  const tokenNow = async (): Promise<string> => {
    token ??= (await routes.readToken({})).token;

    return token;
  };

  return {
    status: (signal) => routes.readStatus({}, signal),
    spools: async (signal) => (await routes.listSpools({}, signal)).spools,
    library: async (signal) => {
      const answer = await routes.readLibrary({}, signal);

      return { rows: answer.rows, stale: answer.stale ?? false };
    },
    link: async (materialsSpool, spool) => {
      await routes.putLink({
        path: { materials_spool: materialsSpool },
        query: { token: await tokenNow() },
        body: spool,
      });
    },
    create: async (materialsSpool) =>
      routes.createSpool({
        path: { materials_spool: materialsSpool },
        query: { token: await tokenNow() },
        body: {},
      }),
    unlink: async (materialsSpool) => {
      await routes.deleteLink({
        path: { materials_spool: materialsSpool },
        query: { token: await tokenNow() },
      });
    },
    plan: (signal) => routes.readPlan({}, signal),
    picks: async (picks) =>
      routes.putPlanPicks({ query: { token: await tokenNow() }, body: picks }),
    apply: async () =>
      (
        await routes.applyPlan({
          query: { token: await tokenNow() },
          body: {},
        })
      ).job ?? null,
    dismiss: async () => {
      await routes.dismissPlan({
        query: { token: await tokenNow() },
        body: {},
      });
    },
    job: async (signal) => (await routes.readPlanJob({}, signal)).job ?? null,
    pairing: (signal) => routes.readPairing({}, signal),
    pair: async () =>
      routes.startPairing({ query: { token: await tokenNow() }, body: {} }),
    cancelPairing: async () => {
      await routes.cancelPairing({ query: { token: await tokenNow() } });
    },
    disconnect: async () => {
      await routes.disconnect({ query: { token: await tokenNow() }, body: {} });
    },
    tools: async (deviceId, signal) =>
      (await routes.listPrinterTools({ path: { device_id: deviceId } }, signal))
        .tools,
  };
};

// A refusal is read by its shape, not `instanceof`: the bundle and the host
// may each hold their own copy of the SDK's ApiError class.
const refusal = (err: unknown): Partial<Pick<ApiError, 'code' | 'body'>> =>
  typeof err === 'object' && err !== null ? err : {};

/** A refusal's code from this module (`spoolbook-connect/…`), if any. */
export const refusalCode = (err: unknown): string | undefined => {
  const code = refusal(err).code;

  return typeof code === 'string' ? code : undefined;
};

/** The sentence a refusal of this module's carries, as the server wrote it. */
const refusalTitle = (err: unknown): string | undefined => {
  const body = refusal(err).body as { title?: unknown } | string | undefined;

  return typeof body === 'object' && typeof body.title === 'string'
    ? body.title
    : undefined;
};

// Refusals whose server title is written for whoever calls the API, keyed to
// what a person reads instead. The rest are written for people already.
const plain: Record<string, string> = {
  'spoolbook-connect/content-type': 'spoolbook.errors.outOfDate',
  'spoolbook-connect/token': 'spoolbook.errors.outOfDate',
  'spoolbook-connect/body': 'spoolbook.errors.outOfDate',
  'spoolbook-connect/spool': 'spoolbook.errors.outOfDate',
  'spoolbook-connect/signed-out': 'spoolbook.errors.signedOut',
  'spoolbook-connect/token-scope': 'spoolbook.errors.tokenScope',
};

/**
 * What to tell a person about a failed call: what happened and what to do.
 * Never the protocol text a refusal carries for a developer.
 */
export const refusalText = (
  err: unknown,
  t: (key: string) => string,
): string => {
  const code = refusalCode(err);
  const key = code === undefined ? undefined : plain[code];
  if (key !== undefined) return t(key);

  const title = code?.startsWith('spoolbook-connect/')
    ? refusalTitle(err)
    : undefined;
  if (title !== undefined) return title;

  return err instanceof Error && err.name === 'NetworkError'
    ? t('spoolbook.errors.network')
    : t('spoolbook.errors.unknown');
};
