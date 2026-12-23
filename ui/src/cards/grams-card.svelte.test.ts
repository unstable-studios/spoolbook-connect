import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import setup from '../index';
import { type Answer, stubHost } from '../test/host';

const NAMESPACE = 'com.github.aux.unstable-studios.spoolbook-connect';

/** The line the card draws for one material. */
const line = (material: string) =>
  page.getByRole('listitem').filter({ hasText: material });

const placed = async (
  answers: readonly Answer[],
  props: { title?: string; w?: number; editing?: boolean } = {},
) => {
  const stub = stubHost(answers);
  void setup(stub.host);
  await render(stub.registered.cards.grams!, {
    props: {
      config: {},
      title: props.title ?? '',
      size: { w: props.w ?? 4, h: 4 },
      editing: props.editing ?? false,
    },
  });

  return stub;
};

const spool = (
  id: string,
  material: string,
  remaining?: number,
  finished?: string,
) => ({
  path: `prusament/pla/${id}`,
  brand: 'prusament',
  filament: 'pla',
  spool: id,
  filament_name: 'PLA',
  brand_name: 'Prusament',
  material,
  ...(remaining === undefined ? {} : { remaining }),
  ...(finished === undefined ? {} : { finished }),
});

const LIBRARY: Answer = {
  status: 200,
  body: {
    revision: 3,
    rows: [
      spool('a', 'PLA', 640),
      spool('b', 'PETG', 900),
      spool('c', 'PLA', 1000),
      spool('d', 'PLA', 0, '2026-12-01'),
    ],
  },
};

describe('the grams card', () => {
  it('adds up the grams left by material, and links to the Spools page', async () => {
    const stub = await placed([LIBRARY]);

    await expect.element(page.getByText('Filament left')).toBeInTheDocument();
    await expect.element(page.getByText('2,540 g total')).toBeInTheDocument();
    await expect
      .element(line('PLA'))
      .toHaveTextContent('PLA 1,640 g · 2 spools');
    await expect
      .element(line('PETG'))
      .toHaveTextContent('PETG 900 g · 1 spool');
    await expect
      .element(page.getByRole('link', { name: 'Open spools' }))
      .toHaveAttribute('href', `/m/${NAMESPACE}/spools`);
    expect(stub.calls[0]?.url).toContain('/library');
    expect(stub.calls).toHaveLength(1);
  });

  it("draws the person's heading, no link while editing, and no counts when narrow", async () => {
    await placed([LIBRARY], { title: 'Shelf', w: 2, editing: true });

    await expect.element(page.getByText('Shelf')).toBeInTheDocument();
    await expect.element(line('PLA')).toHaveTextContent('PLA 1,640 g');
    await expect.element(line('PLA')).not.toHaveTextContent('spools');
    expect(page.getByRole('link').elements()).toHaveLength(0);
  });

  it('says what to set up, as the module says it', async () => {
    await placed([
      {
        status: 409,
        contentType: 'application/problem+json',
        body: {
          code: 'spoolbook-connect/not-set-up',
          status: 409,
          title: 'Enter a library token.',
        },
      },
    ]);

    await expect
      .element(page.getByText('Enter a library token.'))
      .toBeInTheDocument();
  });

  it("says in short that the token's Access can't list", async () => {
    await placed([
      {
        status: 409,
        contentType: 'application/problem+json',
        body: {
          code: 'spoolbook-connect/token-scope',
          status: 409,
          title: 'server text',
        },
      },
    ]);

    await expect
      .element(page.getByText("Library token can't list spools"))
      .toBeInTheDocument();
  });

  it("says Spoolbook can't be read, and reads again on Try again", async () => {
    const stub = await placed([
      {
        status: 502,
        contentType: 'application/problem+json',
        body: {
          code: 'spoolbook-connect/spoolbook',
          status: 502,
          title: "Can't read.",
        },
      },
      LIBRARY,
    ]);

    await expect
      .element(page.getByText("Couldn't read Spoolbook"))
      .toBeInTheDocument();
    await page.getByRole('button', { name: 'Try again' }).click();
    await expect
      .element(line('PETG'))
      .toHaveTextContent('PETG 900 g · 1 spool');
    expect(stub.calls.length).toBeGreaterThanOrEqual(2);
  });

  it('says when every spool is used up', async () => {
    await placed([
      {
        status: 200,
        body: { revision: 1, rows: [spool('d', 'PLA', 0, '2026-12-01')] },
      },
    ]);
    await expect
      .element(page.getByText('Every spool used up'))
      .toBeInTheDocument();
  });

  it('says when the library has no spools', async () => {
    await placed([{ status: 200, body: { revision: 1, rows: [] } }]);
    await expect.element(page.getByText('No spools yet')).toBeInTheDocument();
  });

  it('says a material has no weight rather than 0 g', async () => {
    await placed([
      {
        status: 200,
        body: { revision: 1, rows: [spool('a', 'PLA', 5), spool('b', 'ASA')] },
      },
    ]);
    await expect
      .element(line('ASA'))
      .toHaveTextContent('ASA No weight · 1 spool');
    await expect.element(page.getByText('5 g total')).toBeInTheDocument();
  });

  it('marks a library from an old read', async () => {
    await placed([
      {
        status: 200,
        body: { revision: 1, rows: [spool('a', 'PLA', 5)], stale: true },
      },
    ]);
    await expect
      .element(
        page.getByText(
          "Spoolbook isn't answering. Grams are from its last answer.",
        ),
      )
      .toBeInTheDocument();
  });
});
