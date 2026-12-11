<!--
  The spoolbook section at the foot of a printer's Status tab: each tool, the
  spool on it, the grams Materials has left on it, and its spool in spoolbook.
-->
<script lang="ts">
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

  import { apiOn, type ToolRow } from '../api';
  import { heldHost } from '../host';
  import { toolLabel } from './tool-label';

  interface Props {
    deviceId: string;
  }

  let { deviceId }: Props = $props();
  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);

  let tools = $state<ToolRow[] | undefined>(undefined);
  let failed = $state(false);

  const read = async (id: string, signal: AbortSignal) => {
    try {
      const got = await routes.tools(id, signal);
      if (signal.aborted) return;
      tools = got;
      failed = false;
    } catch {
      if (signal.aborted) return;
      failed = true;
    }
  };

  // Read again for another printer, and stop a read the person left.
  let reading: AbortController | undefined;
  const readNow = (id: string) => {
    reading?.abort();
    reading = new AbortController();
    const signal = AbortSignal.any([reading.signal, host.signal]);
    void read(id, signal);
  };

  $effect(() => {
    tools = undefined;
    failed = false;
    readNow(deviceId);

    return () => reading?.abort();
  });

  const single = $derived(
    (tools ?? []).filter((tool) => !tool.tool_id.includes('.')).length === 1,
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
    {:else if tools === undefined}
      <Skeleton
        class="h-10"
        role="status"
        aria-label={t('spoolbook.printer.loading')}
      />
    {:else if tools.length === 0}
      <p class="text-sm text-muted-foreground">
        {t('spoolbook.printer.noTools')}
      </p>
    {:else}
      <ul class="flex flex-col divide-y divide-border">
        {#each tools as tool (tool.tool_id)}
          <li
            class="flex flex-wrap items-center gap-x-3 gap-y-1 py-2 first:pt-0 last:pb-0"
            data-part="tool"
          >
            <span class="w-20 shrink-0 text-sm text-muted-foreground">
              {toolLabel(t, tool.tool_id, single)}
            </span>
            {#if tool.spool_id === undefined}
              <span class="text-sm text-muted-foreground">
                {t('spoolbook.printer.noSpool')}
              </span>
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
