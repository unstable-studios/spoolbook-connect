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
      (await routes.applyPlan({ query: { token: await tokenNow() } })).job ??
      null,
    dismiss: async () => {
      await routes.dismissPlan({ query: { token: await tokenNow() } });
    },
    job: async (signal) => (await routes.readPlanJob({}, signal)).job ?? null,
    pairing: (signal) => routes.readPairing({}, signal),
    pair: async () =>
      routes.startPairing({ query: { token: await tokenNow() } }),
    cancelPairing: async () => {
      await routes.cancelPairing({ query: { token: await tokenNow() } });
    },
    disconnect: async () => {
      await routes.disconnect({ query: { token: await tokenNow() } });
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

/** The sentence a refusal of this module's carries, for a person to read. */
export const refusalTitle = (err: unknown): string | undefined => {
  const body = refusal(err).body as { title?: unknown } | string | undefined;

  return typeof body === 'object' && typeof body.title === 'string'
    ? body.title
    : undefined;
};
