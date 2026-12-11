import { describe, expect, it } from 'vitest';
import { page } from 'vitest/browser';
import { render } from 'vitest-browser-svelte';

import setup from '../index';
import { type Answer, stubHost } from '../test/host';

const NAMESPACE = 'com.github.aux.unstable-studios.spoolbook-connect';

const opened = async (
  answers: readonly Answer[],
  deviceId = 'core-one-red',
) => {
  const stub = stubHost(answers);
  void setup(stub.host);
  await render(stub.registered.deviceSection.tools!, { props: { deviceId } });

  return stub;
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

  it('shows the grams left and opens the spool in spoolbook', async () => {
    await opened([{ status: 200, body: { tools: [LINKED] } }]);

    await expect.element(page.getByText('Extruder')).toBeInTheDocument();
    await expect.element(page.getByText('640 g left')).toBeInTheDocument();
    const open = page.getByRole('link', { name: 'Open in spoolbook' });
    await expect.element(open).toHaveAttribute('href', LINKED.page);
    await expect.element(open).toHaveAttribute('target', '_blank');
  });

  it('names each tool, and links an unlinked spool from the Spools page', async () => {
    await opened([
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
    ]);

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

  it('says when the printer has no tools', async () => {
    await opened([{ status: 200, body: { tools: [] } }]);

    await expect
      .element(page.getByText('No tools reported'))
      .toBeInTheDocument();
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
