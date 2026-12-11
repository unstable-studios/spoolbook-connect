<!--
  The Spools page: every Materials spool beside the spoolbook spool it sends
  to, grouped by filament and color, with the spools still to link first.
  Linking picks from the library's spools, the closest first.
-->
<script lang="ts">
  import {
    Alert,
    AlertDescription,
    Badge,
    Button,
    Combobox,
    EmptyState,
    ListingSkeleton,
    MaterialSwatch,
    PageHeader,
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
    refusalTitle,
    type LibraryRow,
    type SpoolRow,
  } from '../api';
  import { heldHost } from '../host';
  import { candidates, describe, groupRows } from './group';

  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);
  const grams = (g: number) => t('spoolbook.grams', { grams: Math.round(g) });

  let spools = $state<SpoolRow[] | undefined>(undefined);
  let spoolsFailed = $state(false);
  let library = $state<LibraryRow[]>([]);
  /** Why linking is off: not set up, or spoolbook unreadable. */
  let libraryProblem = $state<'not-set-up' | 'unread' | undefined>(undefined);
  let busy = $state<number | undefined>(undefined);

  const readSpools = async () => {
    try {
      spools = await routes.spools(host.signal);
      spoolsFailed = false;
    } catch {
      spoolsFailed = true;
    }
  };

  const readLibrary = async () => {
    try {
      library = await routes.library(host.signal);
      libraryProblem = undefined;
    } catch (err) {
      libraryProblem =
        refusalCode(err) === 'spoolbook-connect/not-set-up'
          ? 'not-set-up'
          : 'unread';
    }
  };

  $effect(() => {
    // the library first, so moved links read their new path
    void readLibrary().then(readSpools);
  });

  const groups = $derived(groupRows(spools ?? []));
  const linkedPaths = $derived(
    new Set(
      (spools ?? []).flatMap((s) =>
        s.link ? [`${s.link.brand}/${s.link.filament}/${s.link.spool}`] : [],
      ),
    ),
  );
  const byPath = $derived(new Map(library.map((row) => [row.path, row])));

  const link = async (row: SpoolRow, path: string | undefined) => {
    const target = path ? byPath.get(path) : undefined;
    if (!target) return;

    busy = row.id;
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
          why: refusalTitle(err) ?? '',
        }),
      );
    } finally {
      busy = undefined;
    }
  };

  const unlink = async (row: SpoolRow) => {
    busy = row.id;
    try {
      await routes.unlink(row.id);
      toast.success(t('spoolbook.spools.unlinked', { id: row.id }));
      await readSpools();
    } catch (err) {
      toast.error(
        t('spoolbook.spools.unlinkFailed', {
          id: row.id,
          why: refusalTitle(err) ?? '',
        }),
      );
    } finally {
      busy = undefined;
    }
  };

  const linkedTo = (row: SpoolRow): LibraryRow | undefined => {
    if (!row.link) return undefined;
    const path =
      row.link_moved_to ??
      `${row.link.brand}/${row.link.filament}/${row.link.spool}`;

    return byPath.get(path);
  };
</script>

<div
  class="flex flex-col gap-section-gap p-panel-padding-mobile @lg:p-panel-padding"
>
  <PageHeader title={t('spoolbook.spools.title')} />

  {#if libraryProblem === 'not-set-up'}
    <Alert variant="warning" data-part="not-set-up">
      <AlertDescription>{t('spoolbook.spools.notSetUp')}</AlertDescription>
    </Alert>
  {:else if libraryProblem === 'unread'}
    <Alert variant="destructive" data-part="library-unread">
      <AlertDescription>
        <span>{t('spoolbook.spools.libraryUnread')}</span>
        <Button variant="link" onclick={() => void readLibrary()}>
          {t('spoolbook.tryAgain')}
        </Button>
      </AlertDescription>
    </Alert>
  {/if}

  {#if spoolsFailed}
    <Alert variant="destructive" data-part="materials-unread">
      <AlertDescription>
        <span>{t('spoolbook.spools.materialsUnread')}</span>
        <Button variant="link" onclick={() => void readSpools()}>
          {t('spoolbook.tryAgain')}
        </Button>
      </AlertDescription>
    </Alert>
  {:else if spools === undefined}
    <ListingSkeleton label={t('spoolbook.spools.loading')} />
  {:else if spools.length === 0}
    <EmptyState
      headingLevel="h2"
      heading={t('spoolbook.spools.empty.heading')}
      description={t('spoolbook.spools.empty.body')}
    />
  {:else}
    {#each groups as group (group.key)}
      <section class="flex flex-col gap-2" data-part="group">
        <h2 class="flex items-center gap-2 text-sm font-semibold">
          <MaterialSwatch
            class="size-4"
            material={{
              name: group.material,
              colorRgba: group.colorRgba || undefined,
            }}
          />
          <span>{group.brand} {group.material}</span>
          {#if group.unlinked > 0}
            <Badge variant="secondary">
              {t('spoolbook.spools.toLink', { count: group.unlinked })}
            </Badge>
          {/if}
        </h2>

        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t('spoolbook.spools.column.materials')}</TableHead>
              <TableHead class="text-end"
                >{t('spoolbook.spools.column.left')}</TableHead
              >
              <TableHead>{t('spoolbook.spools.column.spoolbook')}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {#each group.rows as row (row.id)}
              {@const twin = linkedTo(row)}
              <TableRow data-part="spool" data-id={row.id}>
                <TableCell>
                  <span class="font-medium">#{row.id}</span>
                  {#if row.archived_at}
                    <Badge variant="outline"
                      >{t('spoolbook.spools.archived')}</Badge
                    >
                  {/if}
                  {#if row.uuid === undefined && row.link}
                    <Badge variant="outline">{t('spoolbook.spools.gone')}</Badge
                    >
                  {/if}
                </TableCell>
                <TableCell class="text-end tabular-nums">
                  {row.remaining_weight_g === undefined
                    ? ''
                    : grams(row.remaining_weight_g)}
                </TableCell>
                <TableCell>
                  {#if row.link}
                    <div class="flex flex-wrap items-center gap-2">
                      <span data-part="linked">
                        {twin
                          ? describe(twin, grams)
                          : `${row.link.brand}/${row.link.filament}/${row.link.spool}`}
                      </span>
                      {#if row.link_moved_to}
                        <span class="text-caption text-muted-foreground">
                          {t('spoolbook.spools.moved', {
                            path: row.link_moved_to,
                          })}
                        </span>
                      {/if}
                      <Button
                        variant="ghost"
                        size="sm"
                        disabled={busy === row.id}
                        onclick={() => void unlink(row)}
                      >
                        {t('spoolbook.spools.unlink')}
                      </Button>
                    </div>
                  {:else if !row.archived_at && libraryProblem === undefined}
                    {@const offered = candidates(row, library, linkedPaths)}
                    {#if offered.length === 0}
                      <span class="text-caption text-muted-foreground">
                        {t('spoolbook.spools.noCandidates')}
                      </span>
                    {:else}
                      <Combobox
                        class="max-w-md"
                        label={t('spoolbook.spools.pickLabel', { id: row.id })}
                        placeholder={t('spoolbook.spools.pick')}
                        value={undefined}
                        items={offered.map((c) => ({
                          value: c.path,
                          label: describe(c, grams),
                        }))}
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
  {/if}
</div>
