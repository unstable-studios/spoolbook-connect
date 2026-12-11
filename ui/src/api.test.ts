// Every write through the real generated client, on a real PrusaConnect: the
// module refuses a POST or PUT that isn't JSON (guarded in
// internal/connect/routes.go), so each one must carry the header and a body.
import { operationTable } from 'spoolbook-connect-client';
import { describe, expect, it } from 'vitest';

import { apiOn, refusalText, type Api } from './api';
import { stubHost } from './test/host';

const writes: Record<string, (api: Api) => Promise<unknown>> = {
  link: (api) =>
    api.link(7, { brand: 'prusament', filament: 'pla', spool: 's1' }),
  unlink: (api) => api.unlink(7),
  create: (api) => api.create(7),
  picks: (api) => api.picks({ skip: [] }),
  apply: (api) => api.apply(),
  dismiss: (api) => api.dismiss(),
  pair: (api) => api.pair(),
  cancelPairing: (api) => api.cancelPairing(),
  disconnect: (api) => api.disconnect(),
};

describe('writes', () => {
  it('covers every write the document declares', async () => {
    const declared = Object.values(operationTable)
      .filter((op) => op.method !== 'GET')
      .map((op) => `${op.method} ${op.path}`)
      .sort();

    const sent = new Set<string>();
    for (const write of Object.values(writes)) {
      const stub = stubHost([
        { status: 200, body: { token: 't0k' } },
        { status: 200, body: {} },
      ]);
      await write(apiOn(stub.host));

      const call = stub.calls.at(-1);
      const path = new URL(call?.url ?? '', 'http://x').pathname;
      const op = Object.values(operationTable).find(
        (o) =>
          o.method === call?.method &&
          new RegExp(`^${o.path.replace(/\{[^}]+\}/g, '[^/]+')}$`).test(path),
      );
      if (op) sent.add(`${op.method} ${op.path}`);
    }

    expect([...sent].sort()).toEqual(declared);
  });

  for (const [name, write] of Object.entries(writes)) {
    it(`${name} sends what the guard accepts`, async () => {
      const stub = stubHost([
        { status: 200, body: { token: 't0k' } },
        { status: 200, body: {} },
      ]);

      await write(apiOn(stub.host));

      const call = stub.calls.at(-1);
      expect(call?.url).toContain('token=t0k');

      if (call?.method === 'DELETE') return;

      expect(call?.contentType).toBe('application/json');
      expect(() => JSON.parse(call?.body ?? '') as unknown).not.toThrow();
    });
  }
});

describe('refusalText', () => {
  const t = (key: string) => `<${key}>`;
  const refused = (code: string, title: string) => ({
    code,
    body: { code, status: 415, title },
  });

  it('never shows the protocol text of a refusal', () => {
    for (const code of ['content-type', 'token', 'body', 'spool']) {
      expect(
        refusalText(refused(`spoolbook-connect/${code}`, 'Send JSON.'), t),
      ).toBe('<spoolbook.errors.outOfDate>');
    }
    expect(
      refusalText(refused('spoolbook-connect/signed-out', 'Sign in.'), t),
    ).toBe('<spoolbook.errors.signedOut>');
  });

  it("shows the module's own sentence for the rest", () => {
    expect(
      refusalText(
        refused('spoolbook-connect/busy', 'Spoolbook has too many codes.'),
        t,
      ),
    ).toBe('Spoolbook has too many codes.');
  });

  it("doesn't show another service's title", () => {
    expect(refusalText(refused('core/forbidden', 'raw'), t)).toBe(
      '<spoolbook.errors.unknown>',
    );
  });

  it('says the connection failed when nothing answered', () => {
    const err = new Error('request failed after 3 attempts');
    err.name = 'NetworkError';

    expect(refusalText(err, t)).toBe('<spoolbook.errors.network>');
  });
});
