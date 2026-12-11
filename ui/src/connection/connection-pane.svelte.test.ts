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

  it('says spoolbook refuses the token, and what to fix', async () => {
    await opened([
      {
        status: 200,
        body: { ...STATUS, paused: { status: 401, error: 'unauthorized' } },
      },
    ]);

    await expect
      .element(page.getByText('spoolbook refuses updates'))
      .toBeInTheDocument();
    await expect
      .element(
        page.getByText(
          "spoolbook doesn't take the token. Check the token and library ID on the Settings tab.",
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
