import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import type { Device } from '@prusa/connect-ui/domain';
import type { ReadonlyFleet } from '@prusa/connect-ui/domain';

import setup from '../index';
import { type Answer, stubHost } from '../test/host';

const NAMESPACE = 'com.github.aux.unstable-studios.spoolbook-connect';
const MATERIALS_TAB =
  '/printers/core-one-red/com.github.aux.prusa3d.materials.tools';

type Reported = NonNullable<Device['tools']>['tools'];

const PLA = { package: { material: { abbreviation: 'PLA' } } };

/** A fleet of one printer whose tool report a test can change. */
const fleetOf = (tools: Reported | undefined) => {
  const held = $state({ tools });
  const fleet: ReadonlyFleet = {
    devices: [],
    loading: false,
    loaded: true,
    error: undefined,
    device: (id) =>
      held.tools === undefined
        ? undefined
        : ({ id, tools: { tools: held.tools } } as unknown as Device),
  };

  return { fleet, held };
};

/** A CORE One: eight heads reported, the first in use. */
const coreOne = (loaded = false): Reported => ({
  ...Object.fromEntries(
    ['1', '2', '3', '4', '5', '6', '7'].map((id) => [id, { active: false }]),
  ),
  '0': {
    active: true,
    material_package_instance: loaded ? PLA : null,
  },
});

interface Told {
  type: string;
  payload?: unknown;
}

/** An event stream a test writes to, in place of GET /api/v1/events. */
const streamOf = () => {
  const waiting: ((e: Told) => void)[] = [];
  const queued: Told[] = [];
  const tell = (e: Told) => {
    const next = waiting.shift();
    if (next) next(e);
    else queued.push(e);
  };
  const events = (options: { signal?: AbortSignal }) => ({
    async *[Symbol.asyncIterator]() {
      while (!options.signal?.aborted) {
        yield await new Promise<Told>((resolve) => {
          const e = queued.shift();
          if (e) resolve(e);
          else waiting.push(resolve);
        });
      }
    },
  });

  return { events, tell };
};

const opened = async (
  answers: readonly Answer[],
  deviceId = 'core-one-red',
  tools?: Reported,
) => {
  const stub = stubHost(answers);
  const { fleet, held } = fleetOf(tools);
  const stream = streamOf();
  Object.assign(stub.host.client, { events: stream.events });
  const host = { ...stub.host, fleet };
  void setup(host);
  const shown = await render(stub.registered.deviceSection.tools!, {
    props: { deviceId },
  });

  return { ...stub, held, shown, host, tell: stream.tell };
};

const LINKED = {
  device_id: 'core-one-red',
  tool_id: '0',
  brand_name: 'Prusament',
  material_name: 'PLA Galaxy Black',
  type: 'PLA',
  color_rgba: '#3d3e3dff',
  spool_id: 3,
  remaining_weight_g: 640.4,
  link: { brand: 'prusament', filament: 'pla', spool: 's1' },
  page: 'https://spoolbook.example/app/spool/prusament/pla/s1?library=lib_x',
};

describe("the printer's section", () => {
  it("reads this printer's tools, as the person", async () => {
    const stub = await opened([{ status: 200, body: { tools: [LINKED] } }]);

    await expect
      .element(page.getByText('Prusament PLA Galaxy Black'))
      .toBeInTheDocument();
    expect(stub.calls[0]?.url).toContain('/printers/core-one-red/tools');
    expect(stub.calls[0]?.authorization).toBeNull();
  });

  it('shows the grams left and opens the spool in Spoolbook', async () => {
    await opened([{ status: 200, body: { tools: [LINKED] } }]);

    await expect.element(page.getByText('Extruder')).toBeInTheDocument();
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    const open = page.getByRole('link', { name: 'Open in Spoolbook' });
    await expect.element(open).toHaveAttribute('href', LINKED.page);
    await expect.element(open).toHaveAttribute('target', '_blank');
  });

  it('names each tool, and links an unlinked spool from the Spools page', async () => {
    await opened(
      [
        {
          status: 200,
          body: {
            tools: [
              LINKED,
              {
                device_id: 'core-one-red',
                tool_id: '1',
                type: 'PETG',
                spool_id: 4,
                remaining_weight_g: 120,
              },
              { device_id: 'core-one-red', tool_id: '2' },
            ],
          },
        },
      ],
      'core-one-red',
      {
        '0': { active: true },
        '1': { active: false },
        '2': { active: false, material_package_instance: PLA },
      },
    );

    await expect.element(page.getByText('Tool 1')).toBeInTheDocument();
    await expect.element(page.getByText('Tool 3')).toBeInTheDocument();
    await expect.element(page.getByText('PETG')).toBeInTheDocument();
    await expect.element(page.getByText('No spool')).toBeInTheDocument();
    await expect
      .element(page.getByRole('link', { name: 'Link spool' }))
      .toHaveAttribute('href', `/m/${NAMESPACE}/spools`);
  });

  it('offers no link for a linked spool while no library is set up', async () => {
    const unpaged = { ...LINKED, page: undefined };
    await opened([{ status: 200, body: { tools: [unpaged] } }]);

    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    expect(page.getByRole('link').elements()).toHaveLength(0);
  });

  it('reads again for another printer', async () => {
    const stub = stubHost([
      { status: 200, body: { tools: [LINKED] } },
      {
        status: 200,
        body: {
          tools: [
            { ...LINKED, device_id: 'core-one-blue', remaining_weight_g: 90 },
          ],
        },
      },
    ]);
    Object.assign(stub.host.client, { events: streamOf().events });
    void setup(stub.host);
    const shown = await render(stub.registered.deviceSection.tools!, {
      props: { deviceId: 'core-one-red' },
    });
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();

    await shown.rerender({ deviceId: 'core-one-blue' });
    await expect.element(page.getByText('90 g left')).toBeInTheDocument();
    expect(stub.calls.map((c) => new URL(c.url, 'http://x').pathname)).toEqual([
      expect.stringContaining('/printers/core-one-red/tools'),
      expect.stringContaining('/printers/core-one-blue/tools'),
    ]);
  });

  it('says when no tool has a spool, in one line', async () => {
    const eight = ['0', '1', '2', '3', '4', '5', '6', '7'].map((id) => ({
      device_id: 'core-one-red',
      tool_id: id,
    }));
    await opened(
      [{ status: 200, body: { tools: eight } }],
      'core-one-red',
      coreOne(),
    );

    await expect
      .element(page.getByText('No spools assigned in Materials'))
      .toBeInTheDocument();
    await expect
      .element(page.getByRole('link', { name: 'Assign spool' }))
      .toHaveAttribute('href', MATERIALS_TAB);
    expect(page.getByText('No spool', { exact: true }).elements()).toHaveLength(
      0,
    );
  });

  it("draws a CORE One's one extruder, not eight tools", async () => {
    const eight = ['0', '1', '2', '3', '4', '5', '6', '7'].map((id) =>
      id === '0' ? LINKED : { device_id: 'core-one-red', tool_id: id },
    );
    await opened(
      [{ status: 200, body: { tools: eight } }],
      'core-one-red',
      coreOne(true),
    );

    await expect.element(page.getByText('Extruder')).toBeInTheDocument();
    expect(page.getByRole('listitem').elements()).toHaveLength(1);
  });

  it('offers Assign spool on a loaded tool with no spool', async () => {
    await opened(
      [
        {
          status: 200,
          body: {
            tools: [LINKED, { device_id: 'core-one-red', tool_id: '1' }],
          },
        },
      ],
      'core-one-red',
      {
        '0': { active: true },
        '1': { active: false, material_package_instance: PLA },
      },
    );

    await expect.element(page.getByText('Tool 2')).toBeInTheDocument();
    await expect
      .element(page.getByRole('link', { name: 'Assign spool' }))
      .toHaveAttribute('href', MATERIALS_TAB);
  });

  it('keeps the list when the host draws it again for the same printer', async () => {
    // The host hands the section a new props object on every telemetry
    // update (`<Row {...subject} />`), with the same printer.
    const { calls, shown } = await opened(
      [{ status: 200, body: { tools: [LINKED] } }],
      'core-one-red',
      coreOne(true),
    );
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    const row = page.getByRole('listitem').element();
    const reads = calls.length;

    for (let i = 0; i < 5; i++) {
      await shown.rerender({ deviceId: 'core-one-red' });
      expect(page.getByRole('status').elements()).toHaveLength(0);
    }
    await new Promise((r) => setTimeout(r, 20));

    expect(calls.length).toBe(reads);
    expect(page.getByRole('listitem').element()).toBe(row);
  });

  it('keeps the list on a poll, and reads only when the tools change', async () => {
    const { calls, held } = await opened(
      [{ status: 200, body: { tools: [LINKED] } }],
      'core-one-red',
      coreOne(true),
    );
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    const row = page.getByRole('listitem').element();
    const reads = calls.length;

    // a poll with the same report reads nothing
    held.tools = coreOne(true);
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.length).toBe(reads);

    // a change reads again; the same answer leaves the row as drawn
    held.tools = {
      ...coreOne(true),
      '0': {
        active: true,
        consumed_weight: 12,
        material_package_instance: PLA,
      },
    };
    await expect.poll(() => calls.length).toBe(reads + 1);
    expect(page.getByRole('listitem').element()).toBe(row);
    expect(page.getByRole('status').elements()).toHaveLength(0);
  });

  it("reads again when Materials changes this printer's tools", async () => {
    const { calls, tell } = await opened(
      [
        { status: 200, body: { tools: [LINKED] } },
        {
          status: 200,
          body: { tools: [{ ...LINKED, remaining_weight_g: 600 }] },
        },
      ],
      'core-one-red',
      coreOne(true),
    );
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    const reads = calls.length;

    // another printer, and a spool not on this one: nothing to read
    tell({
      type: 'com.github.aux.prusa3d.materials.tool',
      payload: { device_id: 'core-one-blue', tool_id: '0' },
    });
    tell({
      type: 'com.github.aux.prusa3d.materials.spool',
      payload: { spool_id: 99 },
    });
    await new Promise((r) => setTimeout(r, 400));
    expect(calls.length).toBe(reads);

    // grams used on this printer's spool: one read for the burst
    for (let i = 0; i < 3; i++)
      tell({
        type: 'com.github.aux.prusa3d.materials.spool',
        payload: { spool_id: 3 },
      });
    await expect.element(page.getByText('600 g left')).toBeInTheDocument();
    expect(calls.length).toBe(reads + 1);
  });

  it('opens again on the last list, and keeps it when a read fails', async () => {
    const { registered } = await opened(
      [
        { status: 200, body: { tools: [LINKED] } },
        {
          status: 502,
          contentType: 'application/problem+json',
          body: {
            code: 'spoolbook-connect/materials',
            status: 502,
            title: 'x',
          },
        },
      ],
      'core-one-red',
      coreOne(true),
    );
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();

    await render(registered.deviceSection.tools!, {
      props: { deviceId: 'core-one-red' },
    });
    expect(page.getByRole('status').elements()).toHaveLength(0);
    await new Promise((r) => setTimeout(r, 20));
    expect(page.getByText('640 g left').elements().length).toBeGreaterThan(0);
    expect(page.getByText("Couldn't read the tools").elements()).toHaveLength(
      0,
    );
  });

  it("says Materials can't be read, and reads again on Try again", async () => {
    const stub = await opened([
      {
        status: 502,
        contentType: 'application/problem+json',
        body: {
          code: 'spoolbook-connect/materials',
          status: 502,
          title: "Can't read Materials' tools.",
        },
      },
      { status: 200, body: { tools: [LINKED] } },
    ]);

    await expect
      .element(page.getByText("Couldn't read the tools"))
      .toBeInTheDocument();
    await page.getByRole('button', { name: 'Try again' }).click();
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    expect(stub.calls.length).toBeGreaterThanOrEqual(2);
  });
});
