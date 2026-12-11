<!--
  A dashboard card: the grams left in the spoolbook library, by material,
  over the spools not used up. It reads the library once, through the same
  one-minute cache the Spools page reads.
-->
<script lang="ts">
  import { Button, Skeleton, TilePanel } from '@prusa/connect-ui/primitives';
  import { moduleIcon, type CardProps } from '@prusa/connect-ui/slots';

  import { apiOn, refusalCode, type LibraryRow } from '../api';
  import { heldHost } from '../host';
  import { tally } from './grams';

  let { title, size, editing }: CardProps = $props();

  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);
  const SpoolIcon = moduleIcon('spool');

  let rows = $state<LibraryRow[] | undefined>(undefined);
  let stale = $state(false);
  let problem = $state<'not-set-up' | 'unread' | undefined>(undefined);
  let reading = $state(false);

  const read = async () => {
    reading = true;
    try {
      const answer = await routes.library(host.signal);
      rows = answer.rows;
      stale = answer.stale;
      problem = undefined;
    } catch (err) {
      problem =
        refusalCode(err) === 'spoolbook-connect/not-set-up'
          ? 'not-set-up'
          : 'unread';
    } finally {
      reading = false;
    }
  };

  void read();

  const counted = $derived(rows === undefined ? undefined : tally(rows));
  const most = $derived(
    Math.max(...(counted?.materials.map((m) => m.grams) ?? []), 1),
  );
  // A narrow card leaves out each material's spool count.
  const wide = $derived(size.w >= 4);
</script>

<TilePanel
  {title}
  fallback={t('spoolbook.cards.grams.heading')}
  subline={counted && counted.spools > 0
    ? t('spoolbook.cards.grams.total', {
        grams: Math.round(counted.grams),
        count: counted.spools,
      })
    : undefined}
>
  {#snippet trailing()}
    {#if !editing}
      <a
        href={host.pageHref('spools')}
        class="shrink-0 rounded-sm p-1 text-muted-foreground hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none"
        aria-label={t('spoolbook.cards.grams.open')}
      >
        <SpoolIcon aria-hidden="true" class="size-4" />
      </a>
    {/if}
  {/snippet}

  {#if problem === 'not-set-up'}
    <p class="text-sm text-muted-foreground">
      {t('spoolbook.cards.grams.notSetUp')}
    </p>
  {:else if problem === 'unread' && counted === undefined}
    <div class="flex flex-col items-start gap-1">
      <p class="text-sm">{t('spoolbook.cards.grams.unread')}</p>
      <Button variant="link" pending={reading} onclick={() => void read()}
        >{t('spoolbook.tryAgain')}</Button
      >
    </div>
  {:else if counted === undefined}
    <Skeleton
      class="h-16"
      role="status"
      aria-label={t('spoolbook.cards.grams.loading')}
    />
  {:else if counted.materials.length === 0}
    <p class="text-sm text-muted-foreground">
      {t('spoolbook.cards.grams.empty')}
    </p>
  {:else}
    <div class="flex min-h-0 flex-col gap-2 overflow-y-auto">
      <ul class="flex flex-col gap-2">
        {#each counted.materials as line (line.material.toLowerCase())}
          <li class="flex flex-col gap-1" data-part="material">
            <div class="flex items-baseline justify-between gap-2 text-sm">
              <span class="truncate font-medium">
                {line.material === ''
                  ? t('spoolbook.cards.grams.unnamed')
                  : line.material}
              </span>
              <span class="shrink-0 tabular-nums">
                {t('spoolbook.grams', { grams: Math.round(line.grams) })}
                {#if wide}
                  <span class="text-muted-foreground">
                    · {t('spoolbook.cards.grams.spools', {
                      count: line.spools,
                    })}
                  </span>
                {/if}
              </span>
            </div>
            <div class="h-1.5 rounded-full bg-muted" aria-hidden="true">
              <div
                class="h-full rounded-full bg-primary"
                style:width={`${String((line.grams / most) * 100)}%`}
              ></div>
            </div>
          </li>
        {/each}
      </ul>
      {#if stale}
        <p class="text-xs text-muted-foreground">
          {t('spoolbook.cards.grams.stale')}
        </p>
      {/if}
    </div>
  {/if}
</TilePanel>
