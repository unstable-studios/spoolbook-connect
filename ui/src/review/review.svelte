<!--
  The first sync: every spool not yet linked, grouped by color, with what
  Apply would do to give it a twin. Nothing is written until Apply; then the
  job's progress, and what it did.
-->
<script lang="ts">
  import { untrack } from 'svelte';

  import {
    Alert,
    AlertDescription,
    AlertTitle,
    Badge,
    Button,
    Card,
    CardContent,
    Collapsible,
    CollapsibleContent,
    CollapsibleTrigger,
    Combobox,
    MaterialSwatch,
    Spinner,
  } from '@prusa/connect-ui/primitives';

  import {
    refusalText,
    type Api,
    type Job,
    type LibraryRow,
    type Picks,
    type PlanAction,
    type PlanAnswer,
    type PlanGroup,
    type SpoolRow,
  } from '../api';
  import { heldHost } from '../host';

  interface Props {
    answer: PlanAnswer;
    routes: Api;
    spools: SpoolRow[];
    library: LibraryRow[];
    /** The plan was applied and its report closed, or put off. */
    onClose: () => void;
  }

  let { answer, routes, spools, library, onClose }: Props = $props();

  const host = heldHost();
  const t = host.t;
  const grams = (g: number) => t('spoolbook.grams', { grams: Math.round(g) });

  // the answer is the plan as first read; each pick replaces it
  const first = untrack(() => answer);
  let plan = $state(first);
  let job = $state<Job | null>(first.job ?? null);
  let open = $state<readonly string[]>([]);
  let saving = $state(false);
  let applying = $state(false);
  let leaving = $state(false);
  /** The picks as made here: a quick second pick builds on the first. */
  let picks = $state(first.picks);
  /** Saves run one after another, each with every pick so far. */
  let queue: Promise<void> = Promise.resolve();
  let progress = $state<HTMLElement | undefined>(undefined);
  let result = $state<HTMLElement | undefined>(undefined);
  let failed = $state<{ title: string; text: string } | undefined>(undefined);
  /** Apply was pressed here, or a running one was found: its report shows. */
  let applied = $state(first.job?.state === 'running');

  const counts = $derived(plan.counts);
  const changes = $derived(
    Object.entries(counts)
      .filter(([kind]) => kind !== 'undecided')
      .reduce((n, [, c]) => n + c, 0),
  );
  const running = $derived(job?.state === 'running');

  const materialsLabel = (id: number | undefined): string => {
    const s = spools.find((row) => row.id === id);
    if (!s) return t('spoolbook.review.materialsSpool', { id: id ?? 0 });

    const left =
      s.remaining_weight_g === undefined
        ? ''
        : `, ${grams(s.remaining_weight_g)}`;

    return t('spoolbook.review.materialsSpoolLeft', { id: s.id, left });
  };

  const spoolbookLabel = (path: string | undefined): string => {
    const row = library.find((r) => r.path === path);
    if (!row) return path ?? '';

    const left = row.remaining === undefined ? '' : `, ${grams(row.remaining)}`;

    return `${path ?? ''}${left}`;
  };

  /** What Apply does to a group: "adds 1 to Materials, links 2 pairs". */
  const summary = (g: PlanGroup): string => {
    const by: Record<string, number> = {};
    for (const a of g.actions) by[a.kind] = (by[a.kind] ?? 0) + 1;

    return Object.entries(by)
      .map(([kind, n]) => t(`spoolbook.review.kind.${kind}`, { count: n }))
      .join(', ');
  };

  const actionLine = (a: PlanAction): string => {
    switch (a.kind) {
      case 'link':
        return t('spoolbook.review.line.link', {
          materials: materialsLabel(a.materials),
          spoolbook: spoolbookLabel(a.spoolbook),
        });
      case 'add_to_materials':
        return t('spoolbook.review.line.toMaterials', {
          spoolbook: spoolbookLabel(a.spoolbook),
        });
      case 'add_to_spoolbook':
        return t('spoolbook.review.line.toSpoolbook', {
          materials: materialsLabel(a.materials),
        });
      case 'merge':
        return t('spoolbook.review.line.merge', {
          from: materialsLabel(a.materials),
          into: materialsLabel(a.into),
        });
      case 'archive':
        return t('spoolbook.review.line.archive', {
          materials: materialsLabel(a.materials),
        });
      case 'finish':
        return t('spoolbook.review.line.finish', {
          spoolbook: spoolbookLabel(a.spoolbook),
        });
      default:
        return t('spoolbook.review.line.undecided', {
          materials: materialsLabel(a.materials),
        });
    }
  };

  const skipKey = (a: PlanAction): string =>
    a.kind === 'add_to_materials'
      ? `s/${a.spoolbook ?? ''}`
      : `m/${String(a.materials ?? 0)}`;

  const colorItems = $derived(
    plan.colors.map((c) => ({
      value: c.key,
      label: `${c.brand} ${c.name} · ${c.color}`,
    })),
  );

  /** Saves still to land: Apply waits for none. */
  let unsaved = $state(0);

  const save = (next: Picks) => {
    picks = next;
    unsaved += 1;
    saving = true;
    failed = undefined;
    queue = queue.then(async () => {
      try {
        plan = await routes.picks(picks);
      } catch (err) {
        failed = {
          title: t('spoolbook.review.notSaved'),
          text: refusalText(err, t),
        };
        picks = plan.picks;
      } finally {
        unsaved -= 1;
        saving = unsaved > 0;
      }
    });
    return queue;
  };

  const pickColor = (g: PlanGroup, key: string | undefined) => {
    const colors = Object.fromEntries(
      Object.entries(picks.colors ?? {}).filter(([k]) => k !== g.key),
    );
    if (key !== undefined) colors[g.key] = key;

    void save({ ...picks, colors });
  };

  /** Every undecided spool of a group goes to spoolbook as a new color. */
  const addGroupToSpoolbook = (g: PlanGroup) => {
    const twins = { ...(picks.twins ?? {}) };
    for (const a of g.actions)
      if (a.kind === 'undecided' && a.materials !== undefined)
        twins[String(a.materials)] = '';

    void save({ ...picks, twins });
  };

  const skip = (a: PlanAction) => {
    const key = skipKey(a);
    const all = picks.skip ?? [];

    void save({ ...picks, skip: [...all, key] });
  };

  const unskipAll = () => void save({ ...picks, skip: [] });

  const toggle = (key: string) => {
    open = open.includes(key) ? open.filter((k) => k !== key) : [...open, key];
  };

  const follow = async () => {
    while (job?.state === 'running') {
      await new Promise((r) => setTimeout(r, 1000));
      if (host.signal.aborted) return;

      try {
        job = await routes.job(host.signal);
      } catch {
        // a missed read waits for the next
      }
    }
  };

  // one follower per run: follow() reads job, which mustn't rerun this
  $effect(() => {
    if (running) untrack(() => void follow());
  });

  const apply = async () => {
    applying = true;
    failed = undefined;
    try {
      await queue;
      job = (await routes.apply()) ?? null;
      applied = true;
    } catch (err) {
      failed = {
        title: t('spoolbook.review.notApplied'),
        text: refusalText(err, t),
      };
    } finally {
      applying = false;
    }
  };

  const later = async () => {
    leaving = true;
    failed = undefined;
    try {
      await routes.dismiss();
      onClose();
    } catch (err) {
      failed = {
        title: t('spoolbook.review.notClosed'),
        text: refusalText(err, t),
      };
    } finally {
      leaving = false;
    }
  };

  // focus follows an Apply made here: to its progress, then to its result
  $effect(() => {
    if (applied) (progress ?? result)?.focus();
  });
</script>

{#if job?.state === 'running'}
  <div bind:this={progress} tabindex="-1" role="status" class="outline-none">
    <Card>
      <CardContent class="flex items-center gap-3 py-6">
        <Spinner />
        <span>
          {t('spoolbook.review.applying', {
            done: job.report.done + (job.report.failed?.length ?? 0),
            total: job.total,
          })}
        </span>
      </CardContent>
    </Card>
  </div>
{:else if job?.state === 'done' && applied && job.error}
  <div bind:this={result} tabindex="-1" role="status" class="outline-none">
    <Alert variant="destructive">
      <AlertTitle>{t('spoolbook.review.notApplied')}</AlertTitle>
      <AlertDescription>{job.error}</AlertDescription>
    </Alert>
  </div>
  <div class="flex gap-2">
    <Button onclick={() => (applied = false)}>
      {t('spoolbook.review.back')}
    </Button>
  </div>
{:else if job?.state === 'done' && applied}
  <div bind:this={result} tabindex="-1" role="status" class="outline-none">
    <Alert variant={job.report.failed?.length ? 'warning' : 'success'}>
      <AlertTitle>
        {job.report.done === 0 && (job.report.failed?.length ?? 0) > 0
          ? t('spoolbook.review.notApplied')
          : t('spoolbook.review.applied')}
      </AlertTitle>
      <AlertDescription>
        <p>{t('spoolbook.review.appliedDone', { count: job.report.done })}</p>
        {#if job.report.failed?.length}
          <p>
            {t('spoolbook.review.appliedFailed', {
              count: job.report.failed.length,
            })}
          </p>
          <ul class="list-disc ps-5">
            {#each job.report.failed as f, i (i)}
              <li>{actionLine(f.action)}</li>
            {/each}
          </ul>
          <Collapsible>
            <CollapsibleTrigger variant="row">
              <span class="text-sm">{t('spoolbook.review.failedDetails')}</span>
            </CollapsibleTrigger>
            <CollapsibleContent>
              <ul class="list-disc ps-5 font-mono text-xs break-words">
                {#each job.report.failed as f, i (i)}
                  <li>
                    {actionLine(f.action)}: {f.code === 'token-scope'
                      ? t('spoolbook.errors.tokenScope')
                      : f.reason}
                  </li>
                {/each}
              </ul>
            </CollapsibleContent>
          </Collapsible>
        {/if}
      </AlertDescription>
    </Alert>
  </div>
  <div class="flex gap-2">
    <Button onclick={onClose}>{t('spoolbook.review.show')}</Button>
  </div>
{:else}
  <div class="flex flex-col gap-4">
    <div>
      <h2 class="text-lg font-semibold">{t('spoolbook.review.title')}</h2>
      <p class="text-sm text-muted-foreground">{t('spoolbook.review.body')}</p>
      {#if plan.plan.linked > 0}
        <p class="text-sm text-muted-foreground">
          {t('spoolbook.review.linked', { count: plan.plan.linked })}
        </p>
      {/if}
    </div>

    {#if failed}
      <Alert variant="destructive">
        <AlertTitle>{failed.title}</AlertTitle>
        <AlertDescription>{failed.text}</AlertDescription>
      </Alert>
    {/if}

    {#if (plan.plan.unweighed?.length ?? 0) > 0}
      <Alert variant="info">
        <AlertDescription>
          {t('spoolbook.review.unweighed', {
            count: plan.plan.unweighed?.length ?? 0,
          })}
        </AlertDescription>
      </Alert>
    {/if}

    {#if (plan.plan.lost?.length ?? 0) > 0}
      <Alert variant="info">
        <AlertDescription>
          {t('spoolbook.review.lost', { count: plan.plan.lost?.length ?? 0 })}
        </AlertDescription>
      </Alert>
    {/if}

    {#if plan.plan.groups.length === 0}
      <p>{t('spoolbook.review.nothing')}</p>
    {/if}

    <Card>
      <CardContent class="divide-y p-0">
        {#each plan.plan.groups as g (g.key)}
          {@const undecided = g.actions.some((a) => a.kind === 'undecided')}
          <div class="flex flex-col gap-2 px-4 py-3">
            <div class="flex flex-wrap items-center gap-3">
              <MaterialSwatch
                class="size-4"
                material={{
                  name: g.name,
                  colorRgba: g.swatch ? `${g.swatch}ff` : undefined,
                  colorName: g.color,
                }}
              />
              <div class="min-w-0 flex-1">
                <div class="font-medium">
                  {g.brand}
                  {g.name}{#if g.color}&nbsp;· {g.color}{/if}
                </div>
                <div class="text-sm text-muted-foreground">
                  {t('spoolbook.review.row', {
                    sides: t('spoolbook.review.sides', {
                      spoolbook: g.spoolbook,
                      materials: g.materials,
                    }),
                    result: summary(g),
                  })}
                </div>
              </div>
              {#if undecided}
                <Badge variant="outline"
                  >{t('spoolbook.review.needsColor')}</Badge
                >
              {/if}
              <Button
                variant="ghost"
                aria-expanded={open.includes(g.key)}
                onclick={() => toggle(g.key)}
              >
                {open.includes(g.key)
                  ? t('spoolbook.review.hide')
                  : t('spoolbook.review.show')}
              </Button>
            </div>

            {#if undecided}
              <div class="flex flex-wrap items-center gap-2">
                <Combobox
                  class="w-full @md:max-w-md"
                  label={t('spoolbook.review.colorLabel', { name: g.name })}
                  placeholder={t('spoolbook.review.pickColor')}
                  value={picks.colors?.[g.key]}
                  items={colorItems}
                  onPick={(key: string | undefined) => pickColor(g, key)}
                />
                <Button
                  variant="secondary"
                  disabled={saving}
                  onclick={() => addGroupToSpoolbook(g)}
                >
                  {t('spoolbook.review.addToSpoolbook')}
                </Button>
              </div>
            {/if}

            {#if open.includes(g.key)}
              <ul class="flex flex-col gap-1 text-sm">
                {#each g.actions as a, i (i)}
                  <li class="flex items-center justify-between gap-2">
                    <span>{actionLine(a)}</span>
                    {#if a.kind !== 'undecided'}
                      <Button
                        variant="link"
                        disabled={saving}
                        aria-label={t('spoolbook.review.skipLabel', {
                          what: actionLine(a),
                        })}
                        onclick={() => skip(a)}
                      >
                        {t('spoolbook.review.skip')}
                      </Button>
                    {/if}
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
        {/each}
      </CardContent>
    </Card>

    {#if (picks.skip?.length ?? 0) > 0}
      <p class="text-sm text-muted-foreground">
        {t('spoolbook.review.skipped', { count: picks.skip?.length ?? 0 })}
        <Button variant="link" disabled={saving} onclick={unskipAll}>
          {t('spoolbook.review.unskip')}
        </Button>
      </p>
    {/if}

    <div class="flex flex-wrap gap-2">
      <Button
        disabled={saving || leaving}
        pending={applying}
        onclick={() => void apply()}
      >
        {changes === 0
          ? t('spoolbook.review.start')
          : t('spoolbook.review.apply', { count: changes })}
      </Button>
      <Button
        variant="secondary"
        disabled={applying}
        pending={leaving}
        onclick={() => void later()}
      >
        {t('spoolbook.review.later')}
      </Button>
    </div>
    <p class="text-sm text-muted-foreground">
      {t('spoolbook.review.laterHelp')}
    </p>
  </div>
{/if}
