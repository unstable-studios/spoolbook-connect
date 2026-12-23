import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import setup from '../index';
import { type Answer, stubHost } from '../test/host';

const opened = async (answers: readonly Answer[]) => {
  const stub = stubHost(answers);
  void setup(stub.host);
  await render(stub.registered.settings.connection!, { props: {} });

  return stub;
};

const STATUS = {
  spoolbook: 'spoolbook.unstablestudios.com',
  library: { id: 'lib_0123456789abcdef', name: 'Shop' },
  pending: [{}, {}],
  printing: [],
};

describe('the connection tab', () => {
  it('shows where updates go and how many wait', async () => {
    await opened([{ status: 200, body: STATUS }]);

    await expect
      .element(page.getByText('spoolbook.unstablestudios.com'))
      .toBeInTheDocument();
    await expect.element(page.getByText('Shop')).toBeInTheDocument();
    await expect
      .element(page.getByText('2', { exact: true }))
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Not sending yet'))
      .not.toBeInTheDocument();
  });

  it('says what to set up', async () => {
    await opened([
      {
        status: 200,
        body: {
          ...STATUS,
          spoolbook: '',
          library: undefined,
          setup: 'Enter a library token.',
        },
      },
    ]);

    await expect.element(page.getByText('Not sending yet')).toBeInTheDocument();
    await expect
      .element(page.getByText('Enter a library token.'))
      .toBeInTheDocument();
  });

  it("says what to do about a token's Access", async () => {
    await opened([
      {
        status: 200,
        body: { ...STATUS, setup: 'server text', setup_code: 'token-scope' },
      },
    ]);

    await expect
      .element(page.getByText('Not syncing spools'))
      .toBeInTheDocument();
    await expect
      .element(page.getByText(/Access isn't “Update, list and add spools”/))
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Not sending yet'))
      .not.toBeInTheDocument();
  });

  it('says Spoolbook refuses the token, and what to fix', async () => {
    await opened([
      {
        status: 200,
        body: { ...STATUS, paused: { status: 401, error: 'unauthorized' } },
      },
    ]);

    await expect
      .element(page.getByText('Spoolbook refuses updates'))
      .toBeInTheDocument();
    await expect
      .element(
        page.getByText(
          "Spoolbook doesn't take the token. Check the token and library ID on the Settings tab.",
        ),
      )
      .toBeInTheDocument();
  });

  it('shows how spools are matched and links to the spools page', async () => {
    await opened([{ status: 200, body: STATUS }]);

    await expect
      .element(page.getByText('The OpenPrintTag tag a printer read'))
      .toBeInTheDocument();
    await expect
      .element(page.getByRole('link', { name: 'Link spools' }))
      .toBeInTheDocument();
  });
});

describe('pairing', () => {
  it('shows the code to enter while pending', async () => {
    await opened([
      {
        status: 200,
        body: {
          state: 'pending',
          host: 'spoolbook.unstablestudios.com',
          user_code: 'BCDF-GHJK',
          verification_uri: 'https://spoolbook.unstablestudios.com/app/pair',
          expires: '2099-01-01T12:00:00Z',
        },
      },
      { status: 200, body: { ...STATUS, library: undefined, setup: 'Pair.' } },
    ]);

    await expect.element(page.getByText('BCDF-GHJK')).toBeInTheDocument();
    await expect
      .element(page.getByRole('link', { name: 'Open Spoolbook' }))
      .toHaveAttribute(
        'href',
        'https://spoolbook.unstablestudios.com/app/pair',
      );
  });

  it('starts pairing with the form token', async () => {
    const stub = await opened([
      {
        status: 200,
        body: { state: 'none', host: 'spoolbook.unstablestudios.com' },
      },
      { status: 200, body: { ...STATUS, library: undefined, setup: 'Pair.' } },
      { status: 200, body: { token: '1.abc' } },
      { status: 200, body: { state: 'pending', user_code: 'BCDF-GHJK' } },
      { status: 200, body: { state: 'pending', user_code: 'BCDF-GHJK' } },
      { status: 200, body: STATUS },
    ]);

    await page.getByRole('button', { name: 'Pair with Spoolbook' }).click();

    await expect.element(page.getByText('BCDF-GHJK')).toBeInTheDocument();
    const start = stub.calls.find(
      (c) => c.method === 'POST' && c.url.includes('/pairing'),
    );
    expect(start?.url).toContain('token=1.abc');
  });

  it('asks before disconnecting', async () => {
    const stub = await opened([
      {
        status: 200,
        body: {
          state: 'paired',
          library: 'lib_0123456789abcdef',
          library_name: 'Shop',
        },
      },
      { status: 200, body: STATUS },
      { status: 200, body: { token: '1.abc' } },
      { status: 204, body: null },
      { status: 200, body: { state: 'none' } },
      { status: 200, body: { ...STATUS, library: undefined, setup: 'Pair.' } },
    ]);

    await expect
      .element(page.getByText('Paired with Shop.'))
      .toBeInTheDocument();
    await page.getByRole('button', { name: 'Disconnect…' }).click();
    await expect
      .element(page.getByText('Disconnect from Shop?'))
      .toBeInTheDocument();
    await page.getByRole('button', { name: 'Disconnect', exact: true }).click();

    await expect
      .element(page.getByRole('button', { name: 'Pair with Spoolbook' }))
      .toBeInTheDocument();
    expect(
      stub.calls.some(
        (c) => c.method === 'POST' && c.url.includes('/disconnect'),
      ),
    ).toBe(true);
  });

  it('stays out of the way when Settings hold a token', async () => {
    await opened([
      { status: 200, body: { state: 'settings' } },
      { status: 200, body: STATUS },
    ]);

    await expect.element(page.getByText('Shop')).toBeInTheDocument();
    await expect
      .element(page.getByRole('button', { name: 'Pair with Spoolbook' }))
      .not.toBeInTheDocument();
  });
});
