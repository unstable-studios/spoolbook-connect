<!--
  The spoolbook page: every Materials spool beside the spoolbook spool it
  sends to, grouped by filament color, the groups with spools to link first.
  Linking picks from the library's spools, the closest first.
-->
<script lang="ts">
  import { tick } from 'svelte';

  import {
    Alert,
    AlertDescription,
    Badge,
    Button,
    Card,
    CardContent,
    Combobox,
    EmptyState,
    ListingNoMatch,
    ListingSearch,
    ListingSkeleton,
    PageHeader,
    Spinner,
    Table,
    TableBody,
    TableCell,
    TableHead,
    TableHeader,
    TableRow,
    toast,
  } from '@prusa/connect-ui/primitives';

  import {
    apiOn,
    refusalCode,
    refusalText,
    type LibraryRow,
    type PlanAnswer,
    type SpoolRow,
  } from '../api';
  import { heldHost } from '../host';
  import Review from '../review/review.svelte';
  import {
    candidates,
    colorNameOf,
    describe,
    groupRows,
    matches,
    swatchOf,
    titleOf,
  } from './group';
  import GroupSwatch from './swatch.svelte';

  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);
  const grams = (g: number) => t('spoolbook.grams', { grams: Math.round(g) });

  /** Groups drawn at a time; "Show more" adds as many again. */
  const PAGE = 40;

  let spools = $state<SpoolRow[] | undefined>(undefined);
  let spoolsFailed = $state(false);
  let library = $state<LibraryRow[]>([]);
  /** Why linking is off: not set up, the token's Access, or no answer. */
  let libraryProblem = $state<
    'not-set-up' | 'token-scope' | 'unread' | undefined
  >(undefined);
  let libraryRead = $state(false);
  /** spoolbook didn't answer the last read: the library is as read before. */
  let libraryStale = $state(false);
  // svelte/reactivity isn't in Connect's import map, so the bundle would
  // carry a second Svelte runtime: plain state that's replaced, not mutated.
  /** Materials spools with a link or an unlink on its way. */
  let busy = $state<readonly number[]>([]);
  /** The spoolbook spool picked for each row whose link is on its way. */
  let picked = $state<readonly { id: number; label: string }[]>([]);
  const isBusy = (id: number) => busy.includes(id);
  const pickedFor = (id: number) => picked.find((p) => p.id === id)?.label;
  let retrying = $state<'spools' | 'library' | undefined>(undefined);
  let query = $state('');
  let shown = $state(PAGE);
  /** The group order first drawn, kept for the visit. */
  let order: string[] = [];

  const readSpools = async () => {
    try {
      spools = await routes.spools(host.signal);
      spoolsFailed = false;
    } catch {
      spoolsFailed = true;
    }
  };

  const problemOf = (code: string | undefined) => {
    if (code === 'spoolbook-connect/not-set-up') return 'not-set-up';
    if (code === 'spoolbook-connect/token-scope') return 'token-scope';

    return 'unread';
  };

  const readLibrary = async () => {
    try {
      const answer = await routes.library(host.signal);
      library = answer.rows;
      libraryStale = answer.stale;
      libraryProblem = undefined;
    } catch (err) {
      libraryProblem = problemOf(refusalCode(err));
    } finally {
      libraryRead = true;
    }
  };

  /** The plan, read once the library is: the review opens on it until applied. */
  let plan = $state<PlanAnswer | undefined>(undefined);
  let reviewing = $state(false);

  const readPlan = async () => {
    try {
      plan = await routes.plan(host.signal);
      reviewing =
        plan.job?.state === 'running' || (plan.review && !plan.dismissed);
    } catch {
      // the review waits for the next visit; linking by hand still works
      plan = undefined;
    }
  };

  const closeReview = async () => {
    reviewing = false;
    await Promise.all([readSpools(), readLibrary(), readPlan()]);
  };

  const retry = async (what: 'spools' | 'library') => {
    retrying = what;
    await (what === 'spools' ? readSpools() : readLibrary());
    retrying = undefined;
  };

  $effect(() => {
    void readSpools();
    void readLibrary().then(() => {
      if (libraryProblem === undefined) void readPlan();
    });
  });

  const pathOf = (row: SpoolRow): string | undefined =>
    row.link
      ? `${row.link.brand}/${row.link.filament}/${row.link.spool}`
      : undefined;

  const groups = $derived.by(() => {
    const out = groupRows(spools ?? [], order);
    if (order.length === 0 && out.length > 0) order = out.map((g) => g.key);
    else for (const g of out) if (!order.includes(g.key)) order.push(g.key);

    return out;
  });
  const colorNames = $derived(
    new Map(groups.map((g) => [g.key, colorNameOf(g.colorRgba, library)])),
  );
  const visible = $derived(
    groups.filter((g) => matches(g, colorNames.get(g.key), query)),
  );
  // A link that moved holds the spool it moved to, so that spool isn't
  // offered to another Materials spool.
  const linkedPaths = $derived(
    new Set(
      (spools ?? []).flatMap((s) => {
        const path = s.link_moved_to ?? pathOf(s);

        return path === undefined ? [] : [path];
      }),
    ),
  );
  const byPath = $derived(new Map(library.map((row) => [row.path, row])));
  /** The picker's list, once per brand and color rather than once per row. */
  const offers = $derived.by(() => {
    const out: Record<string, { value: string; label: string }[]> = {};
    for (const g of visible.slice(0, shown)) {
      const first = g.rows[0];
      if (g.pickKey in out || first === undefined) continue;
      out[g.pickKey] = candidates(first, library, linkedPaths).map((c) => ({
        value: c.path,
        label: describe(c, grams),
      }));
    }

    return out;
  });
  const linking = $derived(libraryRead && libraryProblem === undefined);

  /** After a row redraws, focus what it now holds: Unlink or the picker. */
  const refocus = async (id: number) => {
    await tick();
    document
      .querySelector<HTMLElement>(
        `[data-part="spool"][data-id="${String(id)}"] :is([data-part="unlink"], input, button)`,
      )
      ?.focus();
  };

  const link = async (row: SpoolRow, path: string | undefined) => {
    const target = path ? byPath.get(path) : undefined;
    if (!target || isBusy(row.id)) return;

    busy = [...busy, row.id];
    picked = [...picked, { id: row.id, label: describe(target, grams) }];
    try {
      await routes.link(row.id, {
        brand: target.brand,
        filament: target.filament,
        spool: target.spool,
      });
      toast.success(
        t('spoolbook.spools.linked', { id: row.id, path: target.path }),
      );
      await readSpools();
    } catch (err) {
      toast.error(
        t('spoolbook.spools.linkFailed', {
          id: row.id,
          why: refusalText(err, t),
        }),
      );
    } finally {
      busy = busy.filter((id) => id !== row.id);
      picked = picked.filter((p) => p.id !== row.id);
    }
    await refocus(row.id);
  };

  /** Why the last create of each row failed, until it's tried again. */
  let failedCreates = $state<readonly { id: number; why: string }[]>([]);
  const createFailed = (id: number) =>
    failedCreates.find((f) => f.id === id)?.why;

  const create = async (row: SpoolRow) => {
    if (isBusy(row.id)) return;
    busy = [...busy, row.id];
    picked = [...picked, { id: row.id, label: t('spoolbook.spools.creating') }];
    failedCreates = failedCreates.filter((f) => f.id !== row.id);
    try {
      const link = await routes.create(row.id);
      toast.success(
        t('spoolbook.spools.created', {
          id: row.id,
          path: `${link.brand}/${link.filament}/${link.spool}`,
        }),
      );
      await Promise.all([readSpools(), readLibrary()]);
    } catch (err) {
      failedCreates = [
        ...failedCreates,
        { id: row.id, why: refusalText(err, t) },
      ];
      // linked or gone meanwhile: the list is out of date
      const code = refusalCode(err);
      if (
        code === 'spoolbook-connect/linked' ||
        code === 'spoolbook-connect/not-free' ||
        code === 'spoolbook-connect/store'
      ) {
        await Promise.all([readSpools(), readLibrary()]);
      }
    } finally {
      busy = busy.filter((id) => id !== row.id);
      picked = picked.filter((p) => p.id !== row.id);
    }
    await refocus(row.id);
  };

  const unlink = async (row: SpoolRow) => {
    if (isBusy(row.id)) return;
    busy = [...busy, row.id];
    try {
      await routes.unlink(row.id);
      toast.success(t('spoolbook.spools.unlinked', { id: row.id }));
      await readSpools();
    } catch (err) {
      toast.error(
        t('spoolbook.spools.unlinkFailed', {
          id: row.id,
          why: refusalText(err, t),
        }),
      );
    } finally {
      busy = busy.filter((id) => id !== row.id);
    }
    await refocus(row.id);
  };

  const linkedTo = (row: SpoolRow): LibraryRow | undefined => {
    const path = row.link_moved_to ?? pathOf(row);

    return path === undefined ? undefined : byPath.get(path);
  };

  // A card's own field name on a narrow screen, hidden once the header is back.
  const NAME = 'text-xs font-medium text-muted-foreground @md:hidden';
  const CELL =
    '@max-md:flex @max-md:items-baseline @max-md:justify-between @max-md:gap-3 @max-md:whitespace-normal @max-md:px-0 @max-md:py-1';
  /** A column as wide as what it holds: the Spoolbook spool takes the rest. */
  const FIT = '@md:w-px @md:whitespace-nowrap';
</script>

<section class="@container flex flex-col gap-4">
  <PageHeader
    title={t('spoolbook.spools.title')}
    action={plan?.review && !reviewing
      ? {
          label: t('spoolbook.spools.review'),
          variant: 'secondary',
          onclick: () => (reviewing = true),
        }
      : undefined}
  />

  {#if libraryProblem === 'not-set-up'}
    <Alert variant="warning" data-part="not-set-up">
      <AlertDescription>{t('spoolbook.spools.notSetUp')}</AlertDescription>
    </Alert>
  {:else if libraryProblem === 'token-scope'}
    <Alert variant="warning" data-part="token-scope">
      <AlertDescription>{t('spoolbook.errors.tokenScope')}</AlertDescription>
    </Alert>
  {:else if libraryProblem === 'unread'}
    <Alert variant="destructive" data-part="library-unread">
      <AlertDescription>
        <span>{t('spoolbook.spools.libraryUnread')}</span>
        <Button
          variant="link"
          pending={retrying === 'library'}
          onclick={() => void retry('library')}
        >
          {t('spoolbook.tryAgain')}
        </Button>
      </AlertDescription>
    </Alert>
  {/if}

  {#if libraryStale}
    <Alert variant="info" data-part="library-stale">
      <AlertDescription>{t('spoolbook.spools.libraryStale')}</AlertDescription>
    </Alert>
  {/if}

  {#if spoolsFailed}
    <Alert variant="destructive" data-part="materials-unread">
      <AlertDescription>
        <span>{t('spoolbook.spools.materialsUnread')}</span>
        <Button
          variant="link"
          pending={retrying === 'spools'}
          onclick={() => void retry('spools')}
        >
          {t('spoolbook.tryAgain')}
        </Button>
      </AlertDescription>
    </Alert>
  {/if}

  {#if reviewing && plan}
    <Review
      answer={plan}
      {routes}
      spools={spools ?? []}
      {library}
      onClose={() => void closeReview()}
    />
  {:else}
    <Card>
      <CardContent class="flex flex-col gap-4">
        {#if spools !== undefined && spools.length > 0}
          <ListingSearch
            value={query}
            onValue={(next: string) => {
              query = next;
              shown = PAGE;
            }}
            label={t('spoolbook.spools.search')}
            placeholder={t('spoolbook.spools.searchPlaceholder')}
          />
        {/if}

        <div data-part="listing">
          {#if spools === undefined}
            {#if !spoolsFailed}
              <ListingSkeleton label={t('spoolbook.spools.loading')} rows={9} />
            {/if}
          {:else if spools.length === 0}
            <EmptyState
              headingLevel="h2"
              heading={t('spoolbook.spools.empty.heading')}
              description={t('spoolbook.spools.empty.body')}
            />
          {:else if visible.length === 0}
            <ListingNoMatch
              headingLevel="h2"
              heading={t('spoolbook.spools.noMatch')}
              onClear={() => (query = '')}
            />
          {:else}
            <div class="flex flex-col gap-section-gap">
              {#each visible.slice(0, shown) as group (group.key)}
                {@const colorName = colorNames.get(group.key)}
                {@const swatch = swatchOf(group, library, linkedTo)}
                <!-- the library's name for a color it drew, else the nearest -->
                {@const shownColor = swatch.name ?? colorName}
                {@const headingId = `spoolbook-group-${group.key.replace(/[^a-z0-9]/gi, '-')}`}
                <section
                  class="flex flex-col gap-3"
                  data-part="group"
                  aria-labelledby={headingId}
                >
                  <h2
                    id={headingId}
                    class="flex flex-wrap items-center gap-2 text-sm font-semibold"
                  >
                    <GroupSwatch
                      swatch={{ ...swatch, name: shownColor }}
                      material={group.material}
                      multicolor={t('spoolbook.spools.multicolor')}
                    />
                    <span>
                      {titleOf(group.brand, group.material, shownColor) ||
                        t('spoolbook.spools.unknownMaterial')}
                    </span>
                    {#if group.unlinked > 0}
                      <Badge variant="secondary">
                        {t('spoolbook.spools.toLink', {
                          count: group.unlinked,
                        })}
                      </Badge>
                    {/if}
                  </h2>

                  <Table class="@max-md:block">
                    <TableHeader class="@max-md:hidden">
                      <TableRow>
                        <TableHead class={FIT}
                          >{t('spoolbook.spools.column.materials')}</TableHead
                        >
                        <TableHead class={[FIT, 'text-end']}
                          >{t('spoolbook.spools.column.left')}</TableHead
                        >
                        <TableHead
                          >{t('spoolbook.spools.column.spoolbook')}</TableHead
                        >
                      </TableRow>
                    </TableHeader>
                    <TableBody class="@max-md:block @max-md:space-y-3">
                      {#each group.rows as row (row.id)}
                        {@const twin = linkedTo(row)}
                        <TableRow
                          data-part="spool"
                          data-id={row.id}
                          class="@max-md:rounded-card @max-md:block @max-md:border @max-md:border-border @max-md:p-3"
                        >
                          <TableCell class={[CELL, FIT, 'font-medium']}>
                            <span class={NAME}
                              >{t('spoolbook.spools.column.materials')}</span
                            >
                            <span
                              class="inline-flex flex-wrap items-center gap-2"
                            >
                              <span>#{row.id}</span>
                              {#if row.archived_at}
                                <Badge variant="outline"
                                  >{t('spoolbook.spools.archived')}</Badge
                                >
                              {/if}
                              {#if row.uuid === undefined && row.link}
                                <Badge variant="outline"
                                  >{t('spoolbook.spools.gone')}</Badge
                                >
                              {/if}
                            </span>
                          </TableCell>
                          <TableCell
                            class={[CELL, FIT, 'tabular-nums @md:text-end']}
                          >
                            <span class={NAME}
                              >{t('spoolbook.spools.column.left')}</span
                            >
                            {#if row.remaining_weight_g === undefined}
                              <span class="text-muted-foreground"
                                >{t('spoolbook.spools.unknownLeft')}</span
                              >
                            {:else}
                              {grams(row.remaining_weight_g)}
                            {/if}
                          </TableCell>
                          <TableCell class={CELL}>
                            <span class={NAME}
                              >{t('spoolbook.spools.column.spoolbook')}</span
                            >
                            {#if row.link}
                              <div class="flex flex-wrap items-center gap-2">
                                <span data-part="linked">
                                  {twin
                                    ? describe(twin, grams)
                                    : (row.link_moved_to ?? pathOf(row))}
                                </span>
                                {#if row.link_moved_to}
                                  <span
                                    class="text-caption text-muted-foreground"
                                  >
                                    {t('spoolbook.spools.moved', {
                                      path: row.link_moved_to,
                                    })}
                                  </span>
                                {/if}
                                <Button
                                  variant="ghost"
                                  size="sm"
                                  data-part="unlink"
                                  aria-label={t(
                                    'spoolbook.spools.unlinkLabel',
                                    {
                                      id: row.id,
                                    },
                                  )}
                                  pending={isBusy(row.id)}
                                  onclick={() => void unlink(row)}
                                >
                                  {t('spoolbook.spools.unlink')}
                                </Button>
                              </div>
                            {:else if isBusy(row.id)}
                              <span
                                class="inline-flex items-center gap-2"
                                data-part="linking"
                              >
                                <Spinner size="sm" />
                                <span
                                  >{pickedFor(row.id) ??
                                    t('spoolbook.spools.linking')}</span
                                >
                              </span>
                            {:else if row.archived_at}
                              <span class="text-muted-foreground"
                                >{t('spoolbook.spools.archivedNotLinked')}</span
                              >
                            {:else if !libraryRead}
                              <Spinner size="sm" />
                            {:else if !linking}
                              <span class="text-muted-foreground"
                                >{t('spoolbook.spools.linkingOff')}</span
                              >
                            {:else}
                              {@const offered = offers[group.pickKey] ?? []}
                              {#if offered.length === 0}
                                {@const failed = createFailed(row.id)}
                                <div
                                  class="flex flex-wrap items-center gap-2"
                                  data-part="create"
                                >
                                  <span class="text-muted-foreground">
                                    {t('spoolbook.spools.noCandidates')}
                                  </span>
                                  <Button
                                    variant="secondary"
                                    size="sm"
                                    aria-label={t(
                                      'spoolbook.spools.createLabel',
                                      { id: row.id },
                                    )}
                                    onclick={() => void create(row)}
                                  >
                                    {t('spoolbook.spools.create')}
                                  </Button>
                                </div>
                                {#if failed !== undefined}
                                  <Alert
                                    variant="destructive"
                                    class="mt-2"
                                    data-part="create-failed"
                                  >
                                    <AlertDescription>
                                      {t('spoolbook.spools.createFailed', {
                                        why: failed,
                                      })}
                                    </AlertDescription>
                                  </Alert>
                                {/if}
                              {:else}
                                <Combobox
                                  class="w-full @md:max-w-md"
                                  label={t('spoolbook.spools.pickLabel', {
                                    id: row.id,
                                  })}
                                  placeholder={t('spoolbook.spools.pick')}
                                  value={undefined}
                                  items={offered}
                                  onPick={(path: string | undefined) =>
                                    void link(row, path)}
                                />
                              {/if}
                            {/if}
                          </TableCell>
                        </TableRow>
                      {/each}
                    </TableBody>
                  </Table>
                </section>
              {/each}
            </div>

            {#if visible.length > shown}
              <Button
                variant="secondary"
                class="mt-4"
                onclick={() => (shown += PAGE)}
              >
                {t('spoolbook.spools.more')}
              </Button>
            {/if}
          {/if}
        </div>
      </CardContent>
    </Card>
  {/if}
</section>
