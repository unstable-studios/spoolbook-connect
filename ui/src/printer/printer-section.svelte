<!--
  The spoolbook section at the foot of a printer's Status tab: each tool, the
  spool on it, the grams Materials has left on it, and its spool in spoolbook.
-->
<script module lang="ts">
  import type { ModuleHost } from '@prusa/connect-ui/slots';

  import type { ToolRow } from '../api';

  // The last list read for each printer, for each host the bundle runs
  // under. The host may draw the section again (a new Status tab, a fleet
  // poll): it opens on what it showed, not blank.
  const lastOf = new WeakMap<ModuleHost, Map<string, ToolRow[]>>();
</script>

<script lang="ts">
  import { untrack } from 'svelte';

  import {
    Alert,
    AlertDescription,
    AlertTitle,
    Button,
    Card,
    CardContent,
    MaterialSwatch,
    Skeleton,
  } from '@prusa/connect-ui/primitives';
  import { printerHref } from '@prusa/connect-ui/shell';
  import { moduleTabId } from '@prusa/connect-ui/slots';

  import { apiOn } from '../api';
  import { heldHost } from '../host';
  import { followTools } from './follow';
  import { shownTools, singleHead, toolsKey } from './shown';
  import { toolLabel } from './tool-label';

  interface Props {
    deviceId: string;
  }

  let { deviceId }: Props = $props();
  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);
  // a cache read on mount, never drawn from, so not reactive
  // eslint-disable-next-line svelte/prefer-svelte-reactivity
  const last = lastOf.get(host) ?? new Map<string, ToolRow[]>();
  lastOf.set(host, last);

  // Materials' Tools tab on this printer, where a spool is put on a tool.
  const MATERIALS = 'com.github.aux.prusa3d.materials';
  const assignHref = $derived(
    printerHref(deviceId, moduleTabId(MATERIALS, 'tools')),
  );

  let tools = $state<ToolRow[] | undefined>(untrack(() => last.get(deviceId)));
  let failed = $state(false);

  const same = (a: readonly ToolRow[] | undefined, b: readonly ToolRow[]) =>
    a !== undefined && JSON.stringify(a) === JSON.stringify(b);

  const read = async (id: string, signal: AbortSignal) => {
    try {
      const got = await routes.tools(id, signal);
      if (signal.aborted) return;
      last.set(id, got);
      // the same answer leaves the list as it is drawn
      if (!same(tools, got)) tools = got;
      failed = false;
    } catch {
      if (signal.aborted) return;
      // a failed refresh keeps the list it has
      if (tools === undefined) failed = true;
    }
  };

  let reading: AbortController | undefined;
  const readNow = (id: string) => {
    reading?.abort();
    reading = new AbortController();
    const signal = AbortSignal.any([reading.signal, host.signal]);
    void read(id, signal);
  };

  // Another printer: its own last list, or loading.
  let shownFor = untrack(() => deviceId);
  $effect(() => {
    if (deviceId !== shownFor) {
      shownFor = deviceId;
      tools = last.get(deviceId);
      failed = false;
    }
  });

  // Read on opening, and again when the host's record of the printer's tools
  // changes. The host draws the section again on every telemetry update,
  // with the same printer: that reads nothing.
  const device = $derived(host.fleet.device(deviceId));
  const key = $derived(toolsKey(device));
  let readFor: string | undefined;
  $effect(() => {
    const at = `${deviceId}|${key}`;
    if (at === readFor) return;
    readFor = at;
    const id = deviceId;
    untrack(() => {
      readNow(id);
    });
  });

  // And when Materials tells of a change to this printer's tools or their
  // spools: the record doesn't follow those.
  let following: { id: string; stop: AbortController } | undefined;
  $effect(() => {
    const id = deviceId;
    if (following?.id === id) return;
    following?.stop.abort();
    const stop = new AbortController();
    following = { id, stop };
    untrack(() => {
      followTools(
        host.client,
        id,
        () => (tools ?? []).flatMap((tool) => tool.spool_id ?? []),
        () => {
          readNow(id);
        },
        AbortSignal.any([stop.signal, host.signal]),
      );
    });
  });
  $effect(() => () => {
    reading?.abort();
    following?.stop.abort();
  });

  // Until the fleet answers, which tools are in use isn't known yet.
  const shown = $derived(
    tools && (device !== undefined || host.fleet.loaded)
      ? shownTools(tools, device)
      : undefined,
  );
  const single = $derived(singleHead(shown ?? []));
  const anySpool = $derived(
    (shown ?? []).some((tool) => tool.spool_id !== undefined),
  );
  const nameOf = (tool: ToolRow): string => {
    const name = [tool.brand_name, tool.material_name]
      .filter(Boolean)
      .join(' ');
    if (name !== '') return name;

    return tool.type ?? t('spoolbook.printer.unknownMaterial');
  };
</script>

<Card>
  <CardContent>
    {#if failed}
      <Alert variant="destructive">
        <AlertTitle>{t('spoolbook.printer.unread.title')}</AlertTitle>
        <AlertDescription class="flex flex-col items-start gap-2">
          <p>{t('spoolbook.printer.unread.body')}</p>
          <Button
            variant="link"
            onclick={() => {
              failed = false;
              tools = undefined;
              readNow(deviceId);
            }}>{t('spoolbook.tryAgain')}</Button
          >
        </AlertDescription>
      </Alert>
    {:else if shown === undefined}
      <Skeleton
        class="h-10"
        role="status"
        aria-label={t('spoolbook.printer.loading')}
      />
    {:else if !anySpool}
      <p
        class="flex flex-wrap items-center gap-x-3 text-sm text-muted-foreground"
      >
        <span>{t('spoolbook.printer.none')}</span>
        <a
          class="text-sm text-link underline-offset-4 hover:underline"
          href={assignHref}>{t('spoolbook.printer.assign')}</a
        >
      </p>
    {:else}
      <ul class="flex flex-col divide-y divide-border">
        {#each shown as tool (tool.tool_id)}
          <li
            class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 first:pt-0 last:pb-0"
            data-part="tool"
          >
            <span class="w-20 shrink-0 text-sm text-muted-foreground">
              {toolLabel(t, tool.tool_id, single)}
            </span>
            {#if tool.spool_id === undefined}
              <span class="flex-1 text-sm text-muted-foreground">
                {t('spoolbook.printer.noSpool')}
              </span>
              <a
                class="text-sm text-link underline-offset-4 hover:underline"
                href={assignHref}>{t('spoolbook.printer.assign')}</a
              >
            {:else}
              <span class="flex min-w-0 flex-1 items-center gap-2">
                <MaterialSwatch
                  class="size-4 shrink-0"
                  material={{
                    name: nameOf(tool),
                    colorRgba:
                      tool.color_rgba === '' ? undefined : tool.color_rgba,
                  }}
                />
                <span class="truncate text-sm" title={nameOf(tool)}>
                  {nameOf(tool)}
                </span>
              </span>
              {#if tool.remaining_weight_g !== undefined}
                <span class="text-sm tabular-nums">
                  {t('spoolbook.printer.left', {
                    grams: Math.round(tool.remaining_weight_g),
                  })}
                </span>
              {/if}
              {#if tool.page}
                <a
                  class="text-sm text-link underline-offset-4 hover:underline"
                  href={tool.page}
                  target="_blank"
                  rel="noopener noreferrer">{t('spoolbook.printer.open')}</a
                >
              {:else if !tool.link}
                <a
                  class="text-sm text-link underline-offset-4 hover:underline"
                  href={host.pageHref('spools')}
                  >{t('spoolbook.printer.link')}</a
                >
              {/if}
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </CardContent>
</Card>
