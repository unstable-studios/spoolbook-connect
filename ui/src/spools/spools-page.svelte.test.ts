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

const PLAN = {
  review: true,
  dismissed: false,
  plan: {
    linked: 0,
    groups: [
      {
        key: 'prusament/pla/galaxy-black',
        brand: 'Prusament',
        name: 'PLA',
        color: 'Galaxy Black',
        swatch: '#3d3e3d',
        spoolbook: 1,
        materials: 1,
        actions: [
          {
            kind: 'link',
            materials: 7,
            spoolbook: 'prusament/pla/s1',
            rung: 'name',
          },
        ],
      },
      {
        key: 'materials/m-petg',
        brand: 'Generic',
        name: 'PETG',
        spoolbook: 0,
        materials: 1,
        actions: [{ kind: 'undecided', materials: 8 }],
      },
    ],
  },
  counts: {
    link: 1,
    add_to_materials: 0,
    add_to_spoolbook: 0,
    merge: 0,
    undecided: 1,
    archive: 0,
    finish: 0,
  },
  colors: [
    {
      key: 'prusament/pla/galaxy-black',
      brand: 'Prusament',
      name: 'PLA',
      color: 'Galaxy Black',
    },
  ],
  picks: {},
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
    expect(Object.keys(stub.registered.deviceSection)).toEqual(['tools']);
    expect(Object.keys(stub.registered.cards)).toEqual(['grams']);
    expect(Object.keys(stub.registered.deviceCard)).toEqual([]);
  });
});

describe('the spools page', () => {
  it('groups the spools, offers a picker for one to link, and shows where a link moved', async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: LIBRARY },
      { status: 200, body: { ...PLAN, review: false } },
    ]);
    await opened(stub);

    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect.element(page.getByText('1 to link')).toBeInTheDocument();
    await expect
      .element(
        page.getByRole('combobox', {
          name: 'Spoolbook spool for Materials spool #7',
        }),
      )
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Now prusament/pla/s9'))
      .toBeInTheDocument();
    await expect
      .element(page.getByText('Not in Materials'))
      .toBeInTheDocument();

    // both asked at once, Materials' spools first; the plan once the library is read
    await expect
      .poll(() => stub.calls.map((c) => c.url))
      .toEqual([`${MOUNT}/spools`, `${MOUNT}/library`, `${MOUNT}/plan`]);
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
          'Enter the library token and library ID under Settings, Extensions, Spoolbook, Settings.',
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).not.toBeInTheDocument();
  });

  it("says what to do when the token's Access can't list", async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      {
        status: 409,
        body: {
          code: 'spoolbook-connect/token-scope',
          status: 409,
          title: 'server text',
        },
        contentType: 'application/problem+json',
      },
    ]);
    await opened(stub);

    await expect
      .element(page.getByText(/Access isn't “Update, list and add spools”/))
      .toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).not.toBeInTheDocument();
  });

  it('keeps the table when Spoolbook is down', async () => {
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
          "Couldn't reach Spoolbook. Check the address on the Settings tab.",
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

  it('offers no Spoolbook spool a moved link now holds', async () => {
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

  it("says when the spools offered are from Spoolbook's last answer", async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: { ...LIBRARY, stale: true } },
    ]);
    await opened(stub);

    await expect
      .element(
        page.getByText(
          "Spoolbook isn't answering. The spools offered are from its last answer.",
        ),
      )
      .toBeInTheDocument();
    await expect.element(page.getByRole('combobox')).toBeInTheDocument();
  });
});

describe('the first sync review', () => {
  it('opens before the table until the plan is applied, and applies it', async () => {
    const running = {
      state: 'running',
      started: '2026-12-10T00:00:00Z',
      total: 1,
      report: { done: 0, waiting: 0, lost: 0 },
    };
    const done = {
      ...running,
      state: 'done',
      ended: '2026-12-10T00:00:01Z',
      report: { done: 1, waiting: 0, lost: 0 },
    };
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: LIBRARY },
      { status: 200, body: PLAN },
      { status: 200, body: { token: '1.abc' } },
      { status: 202, body: { job: running } },
      { status: 200, body: { job: done } },
    ]);
    await opened(stub);

    await expect.element(page.getByText('First sync')).toBeInTheDocument();
    await expect.element(page.getByText('Needs a color')).toBeInTheDocument();
    await expect
      .element(page.getByRole('combobox', { name: 'Spoolbook color for PETG' }))
      .toBeInTheDocument();

    await page.getByRole('button', { name: 'Apply 1 change' }).click();

    await expect.element(page.getByText('Sync applied')).toBeInTheDocument();
    await expect.element(page.getByText('1 change made')).toBeInTheDocument();

    const apply = stub.calls.find((c) => c.url.includes('/plan/apply'));
    expect(apply?.method).toBe('POST');
    expect(apply?.url).toContain('token=1.abc');
  });

  it('puts the review off with Review later and offers it again', async () => {
    const stub = started([
      { status: 200, body: SPOOLS },
      { status: 200, body: LIBRARY },
      { status: 200, body: PLAN },
      { status: 200, body: { token: '1.abc' } },
      { status: 204, body: null },
      { status: 200, body: SPOOLS },
      { status: 200, body: LIBRARY },
      { status: 200, body: { ...PLAN, dismissed: true } },
    ]);
    await opened(stub);

    await page.getByRole('button', { name: 'Review later' }).click();

    await expect.element(page.getByText('#7')).toBeInTheDocument();
    await expect
      .element(page.getByRole('button', { name: 'Review sync' }))
      .toBeInTheDocument();
  });

  it('creates a spool in Spoolbook when none is free, and says why it could not', async () => {
    const gradient = {
      id: 12,
      uuid: 'u12',
      brand_name: 'Polymaker',
      material_name: 'Panchroma Gradient Matte PLA Spring',
      remaining_weight_g: 1000,
    };
    const used = {
      path: 'polymaker/panchroma-gradient/s1',
      brand: 'polymaker',
      filament: 'panchroma-gradient',
      spool: 's1',
      brand_name: 'Polymaker',
      filament_name: 'Panchroma Gradient Matte PLA',
      material: 'PLA',
      color: 'Spring',
      swatch: ['#F4A6C0', '#A6E3A1'],
      finished: '2026-11-01',
    };
    const library = { revision: 3, rows: [used] };
    const made = {
      ...used,
      path: 'polymaker/panchroma-gradient/s2',
      spool: 's2',
      finished: undefined,
    };
    const stub = started([
      { status: 200, body: { spools: [gradient] } },
      { status: 200, body: library },
      { status: 200, body: { ...PLAN, review: false } },
      { status: 200, body: { token: 'tok' } },
      {
        status: 502,
        body: {
          code: 'spoolbook-connect/create',
          status: 502,
          title: 'No such color.',
        },
        contentType: 'application/problem+json',
      },
      {
        status: 200,
        body: {
          outside_spool: 12,
          brand: 'polymaker',
          filament: 'panchroma-gradient',
          spool: 's2',
        },
      },
      {
        status: 200,
        body: {
          spools: [
            {
              ...gradient,
              link: {
                brand: 'polymaker',
                filament: 'panchroma-gradient',
                spool: 's2',
              },
            },
          ],
        },
      },
      { status: 200, body: { revision: 4, rows: [used, made] } },
    ]);
    await opened(stub);

    // the heading names the brand and the material once, and the swatch is
    // the library's gradient
    await expect
      .element(
        page.getByRole('heading', {
          name: 'Spring Polymaker Panchroma Gradient Matte PLA Spring 1 to link',
        }),
      )
      .toBeInTheDocument();
    const swatch = page.getByRole('img', { name: 'Spring' });
    await expect.element(swatch).toBeInTheDocument();
    expect(swatch.element().getAttribute('style')).toContain(
      'linear-gradient(135deg, rgb(244, 166, 192), rgb(166, 227, 161))',
    );

    await expect
      .element(page.getByText('No free Spoolbook spools'))
      .toBeInTheDocument();
    const create = page.getByRole('button', {
      name: 'Create Materials spool #12 in Spoolbook',
    });
    await create.click();
    await expect
      .element(page.getByText("Couldn't create in Spoolbook. No such color."))
      .toBeInTheDocument();

    await create.click();
    await expect
      .element(
        page.getByText('Polymaker Panchroma Gradient Matte PLA · Spring · s2'),
      )
      .toBeInTheDocument();
    await expect
      .element(
        page.getByText("Couldn't create in Spoolbook.", { exact: false }),
      )
      .not.toBeInTheDocument();

    const posts = stub.calls.filter((c) => c.method === 'POST');
    expect(posts.map((c) => c.url)).toEqual([
      `${MOUNT}/spools/12/create?token=tok`,
      `${MOUNT}/spools/12/create?token=tok`,
    ]);
  });

  it('reads the spools again when a create finds the spool linked', async () => {
    const free = {
      id: 12,
      uuid: 'u12',
      brand_name: 'Polymaker',
      material_name: 'PLA',
    };
    const linked = {
      ...free,
      link: { brand: 'polymaker', filament: 'pla', spool: 's4' },
    };
    const stub = started([
      { status: 200, body: { spools: [free] } },
      { status: 200, body: { revision: 3, rows: [] } },
      { status: 200, body: { ...PLAN, review: false } },
      { status: 200, body: { token: 'tok' } },
      {
        status: 409,
        body: {
          code: 'spoolbook-connect/linked',
          status: 409,
          title: 'This spool is linked already.',
        },
        contentType: 'application/problem+json',
      },
      { status: 200, body: { spools: [linked] } },
      { status: 200, body: { revision: 3, rows: [] } },
    ]);
    await opened(stub);

    await page
      .getByRole('button', { name: 'Create Materials spool #12 in Spoolbook' })
      .click();
    await expect
      .element(page.getByText('polymaker/pla/s4'))
      .toBeInTheDocument();
    await expect
      .element(page.getByRole('button', { name: /Create Materials spool/ }))
      .not.toBeInTheDocument();
  });
});
