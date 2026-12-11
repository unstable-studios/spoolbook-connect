import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import setup from '../index';
import { type Answer, type Stub, stubHost } from '../test/host';

// The whole module as the app drives it: the stub host runs the bundle's
// setup, and each case renders what it registered. The page reads the library
// and Materials' spools at once: Materials' spools are asked first.

const MOUNT =
  '/api/v1/modules/com.github.aux.unstable-studios.spoolbook-connect';

const LIBRARY = {
  revision: 3,
  rows: [
    {
      path: 'prusament/pla/s1',
      brand: 'prusament',
      filament: 'pla',
      spool: 's1',
      brand_name: 'Prusament',
      filament_name: 'PLA',
      material: 'PLA',
      color: 'Galaxy Black',
      swatch: ['#3D3E3D'],
      remaining: 640,
    },
  ],
};

const SPOOLS = {
  spools: [
    {
      id: 7,
      uuid: 'u7',
      brand_name: 'Prusament',
      material_name: 'PLA',
      color_rgba: '#3d3e3dff',
      remaining_weight_g: 612,
    },
    {
      id: 9,
      link: { brand: 'prusament', filament: 'pla-old', spool: 's9' },
      link_moved_to: 'prusament/pla/s9',
    },
  ],
};

const started = (answers: readonly Answer[]): Stub => {
  const stub = stubHost(answers);
  void setup(stub.host);

  return stub;
};

const opened = async (stub: Stub): Promise<void> => {
  const component = stub.registered.pages.spools;
  expect(component, 'the module registered no page at spools').toBeDefined();
  await render(component!);
};

describe('the module', () => {
  it('registers what module.yaml contributes, and nothing else', () => {
    const stub = started([{ status: 200, body: {} }]);

    expect(Object.keys(stub.registered.pages)).toEqual(['spools']);
    expect(Object.keys(stub.registered.settings)).toEqual(['connection']);
  });
});

describe('the spools page', () => {
  it('groups the spools, offers a picker for one to link, and shows where a link moved', async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: LIBRARY },
    ]);
    await opened(stub);

    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect.element(page.getByText('1 to link')).toBeInTheDocument();
    await expect
      .element(
        page.getByRole('combobox', {
          name: 'spoolbook spool for Materials spool #7',
        }),
      )
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Now prusament/pla/s9'))
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Not in Materials'))
      .toBeInTheDocument();

    // both asked at once, Materials' spools first
    expect(stub.calls.map((c) => c.url)).toEqual([
      `${MOUNT}/spools`,
      `${MOUNT}/library`,
    ]);
    expect(stub.calls.every((c) => c.authorization === null)).toBe(true);
  });

  it('says what to set up, and still lists the spools, when there are no settings', async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      {
        status: 409,
        body: {
          code: 'spoolbook-connect/not-set-up',
          status: 409,
          title: 'Enter a library token.',
        },
        contentType: 'application/problem+json',
      },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          'Enter the library token and library ID under Settings, Extensions, spoolbook, Settings.',
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).not.toBeInTheDocument();
  });

  it('keeps the table when spoolbook is down', async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      {
        status: 502,
        body: {
          code: 'spoolbook-connect/spoolbook',
          status: 502,
          title: "Can't read.",
        },
        contentType: 'application/problem+json',
      },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          "Couldn't reach spoolbook. Check the address on the Settings tab.",
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByText('#7')).toBeInTheDocument();
  });

  it('says so when Materials has no spools', async () => {
    const stub = started([
      { status: 200, body: { spools: [] } },
      { status: 200, body: LIBRARY },
    ]);
    await opened(stub);

    await expect
      .element(page.getByText('No spools in Materials'))
      .toBeInTheDocument();
  });

  it('offers no spoolbook spool a moved link now holds', async () => {
    const moved = {
      ...LIBRARY.rows[0],
      path: 'prusament/pla/s9',
      spool: 's9',
      color: 'Moved Black',
    };
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: { ...LIBRARY, rows: [...LIBRARY.rows, moved] } },
    ]);
    await opened(stub);

    await page.getByRole('combobox').click();
    await expect
      .element(page.getByRole('option', { name: /Galaxy Black/ }))
      .toBeInTheDocument();
    await expect
      .element(page.getByRole('option', { name: /Moved Black/ }))
      .not.toBeInTheDocument();
  });

  it("says when the spools offered are from spoolbook's last answer", async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: { ...LIBRARY, stale: true } },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          "spoolbook isn't answering. The spools offered are from its last answer.",
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).toBeInTheDocument();
  });
});
