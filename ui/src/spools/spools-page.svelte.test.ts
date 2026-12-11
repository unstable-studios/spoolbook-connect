import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import setup from '../index';
import { type Answer, type Stub, stubHost } from '../test/host';

// The whole module as the app drives it: the stub host runs the bundle's
// setup, and each case renders what it registered. The page reads the library
// first, then Materials' spools.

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
    expect(Object.keys(stub.registered.settings)).toEqual([
      'connection',
      'matching',
    ]);
  });
});

describe('the spools page', () => {
  it('groups the spools, offers a picker for one to link, and shows where a link moved', async () => {
    const stub = started([
      { status: 200, body: LIBRARY },
      { status: 200, body: SPOOLS },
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

    expect(stub.calls.map((c) => c.url)).toEqual([
      `${MOUNT}/library`,
      `${MOUNT}/spools`,
    ]);
    expect(stub.calls.every((c) => c.authorization === null)).toBe(true);
  });

  it('says what to set up, and still lists the spools, when there are no settings', async () => {
    const stub = started([
      {
        status: 409,
        body: {
          code: 'spoolbook-connect/not-set-up',
          status: 409,
          title: 'Enter a library token.',
        },
        contentType: 'application/problem+json',
      },
      { status: 200, body: SPOOLS },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          "Linking needs the token and library ID on this extension's Settings tab.",
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).not.toBeInTheDocument();
  });

  it('keeps the table when spoolbook is down', async () => {
    const stub = started([
      {
        status: 502,
        body: {
          code: 'spoolbook-connect/spoolbook',
          status: 502,
          title: "Can't read.",
        },
        contentType: 'application/problem+json',
      },
      { status: 200, body: SPOOLS },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          "Can't read the spoolbook library. Linking is off until it answers.",
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByText('#7')).toBeInTheDocument();
  });

  it('says so when Materials has no spools', async () => {
    const stub = started([
      { status: 200, body: LIBRARY },
      { status: 200, body: { spools: [] } },
    ]);
    await opened(stub);

    await expect
      .element(page.getByText('No spools in Materials'))
      .toBeInTheDocument();
  });
});
