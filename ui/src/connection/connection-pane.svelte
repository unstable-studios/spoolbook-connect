<!--
  The Connection tab, first on this extension's page under Settings,
  Extensions: where updates go, whether they go, what to fix when they
  don't, and how spools are matched.
-->
<script lang="ts">
  import {
    Alert,
    AlertDescription,
    AlertTitle,
    Button,
    KeyValueList,
    SettingsPane,
    type KeyValueRow,
  } from '@prusa/connect-ui/primitives';

  import { apiOn, type Status } from '../api';
  import { heldHost } from '../host';
  import PairingSection from './pairing.svelte';

  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);

  let status = $state<Status | undefined>(undefined);
  let unread = $state(false);
  let reading = $state(false);

  const read = async () => {
    reading = true;
    try {
      status = await routes.status(host.signal);
      unread = false;
    } catch {
      unread = true;
    } finally {
      reading = false;
    }
  };

  $effect(() => {
    void read();
  });

  const rows = $derived.by((): KeyValueRow[] => [
    {
      id: 'address',
      label: t('spoolbook.connection.address'),
      value: status?.spoolbook === '' ? undefined : status?.spoolbook,
      mono: true,
    },
    {
      id: 'library',
      label: t('spoolbook.connection.library'),
      value: status?.library
        ? status.library.name || status.library.id
        : undefined,
    },
    {
      id: 'waiting',
      label: t('spoolbook.connection.waiting'),
      value: status ? String(status.pending.length) : undefined,
    },
    {
      id: 'printing',
      label: t('spoolbook.connection.printing'),
      value: status ? String(status.printing.length) : undefined,
    },
  ]);

  const paused = $derived(status?.paused as { status?: number } | undefined);
  const pausedText = $derived.by(() => {
    const code = paused?.status ?? 0;
    if (code === 401 || code === 403)
      return t('spoolbook.connection.paused.token');
    if (code >= 300 && code < 400)
      return t('spoolbook.connection.paused.moved');

    return t('spoolbook.connection.paused.other', { status: String(code) });
  });
</script>

<SettingsPane
  title={t('spoolbook.connection.title')}
  description={status?.library && status.spoolbook
    ? t('spoolbook.connection.sending', {
        library: status.library.name || status.library.id,
        address: status.spoolbook,
      })
    : undefined}
  edged
>
  <div
    class="flex max-w-3xl flex-col gap-section-gap p-panel-padding-mobile @lg/pane:p-panel-padding"
  >
    {#if unread}
      <Alert variant="destructive" data-part="unread">
        <AlertTitle>{t('spoolbook.connection.unread.title')}</AlertTitle>
        <AlertDescription>
          <span>{t('spoolbook.connection.unread.body')}</span>
          <Button variant="link" pending={reading} onclick={() => void read()}>
            {t('spoolbook.tryAgain')}
          </Button>
        </AlertDescription>
      </Alert>
    {/if}

    {#if status?.setup}
      {@const scope = status.setup_code === 'token-scope'}
      <Alert variant="warning" data-part="setup">
        <AlertTitle>
          {t(
            scope
              ? 'spoolbook.connection.tokenScope.title'
              : 'spoolbook.connection.setUp.title',
          )}
        </AlertTitle>
        <AlertDescription>
          <p>{scope ? t('spoolbook.errors.tokenScope') : status.setup}</p>
        </AlertDescription>
      </Alert>
    {/if}

    {#if paused}
      <Alert variant="destructive" data-part="paused">
        <AlertTitle>{t('spoolbook.connection.paused.title')}</AlertTitle>
        <AlertDescription>{pausedText}</AlertDescription>
      </Alert>
    {/if}

    {#if status?.converting}
      <Alert variant="info" data-part="converting">
        <AlertTitle>{t('spoolbook.connection.converting.title')}</AlertTitle>
        <AlertDescription>{status.converting}</AlertDescription>
      </Alert>
    {/if}

    <PairingSection {routes} onChange={() => void read()} />

    {#if !unread}
      <div data-part="facts" aria-busy={status === undefined}>
        <KeyValueList {rows} />
      </div>
    {/if}

    <section class="flex flex-col gap-3" data-part="matching">
      <h3 class="text-sm font-semibold">
        {t('spoolbook.connection.matching')}
      </h3>
      <p class="text-body">{t('spoolbook.connection.matching.order')}</p>
      <ol class="text-body ms-5 list-decimal space-y-1">
        <li>{t('spoolbook.connection.matching.tag')}</li>
        <li>{t('spoolbook.connection.matching.material')}</li>
        <li>{t('spoolbook.connection.matching.barcode')}</li>
        <li>{t('spoolbook.connection.matching.name')}</li>
      </ol>
      <div>
        <Button variant="secondary">
          {#snippet child({ props }: { props: Record<string, unknown> })}
            <a
              {...props}
              href={host.pageHref('spools')}
              data-part="open-spools"
            >
              {t('spoolbook.connection.openSpools')}
            </a>
          {/snippet}
        </Button>
      </div>
    </section>
  </div>
</SettingsPane>
