<!--
  The Connection tab, first on this module's page under Settings, Extensions:
  where updates go, whether they go, and what to fix when they don't.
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

  const host = heldHost();
  const t = host.t;
  const routes = apiOn(host);

  let status = $state<Status | undefined>(undefined);
  let unread = $state(false);

  const read = () => {
    unread = false;
    void routes.status(host.signal).then(
      (answer) => {
        status = answer;
      },
      () => {
        unread = true;
      },
    );
  };

  $effect(read);

  const rows = $derived.by((): KeyValueRow[] => {
    if (!status) return [];

    return [
      {
        id: 'address',
        label: t('spoolbook.connection.address'),
        value: status.spoolbook === '' ? undefined : status.spoolbook,
        mono: true,
      },
      {
        id: 'library',
        label: t('spoolbook.connection.library'),
        value: status.library
          ? status.library.name || status.library.id
          : undefined,
      },
      {
        id: 'waiting',
        label: t('spoolbook.connection.waiting'),
        value: String(status.pending.length),
      },
      {
        id: 'printing',
        label: t('spoolbook.connection.printing'),
        value: String(status.printing.length),
      },
    ];
  });

  const paused = $derived(
    status?.paused as { status?: number; error?: string } | undefined,
  );
</script>

<SettingsPane title={t('spoolbook.connection.title')} edged>
  <div
    class="flex max-w-3xl flex-col gap-section-gap p-panel-padding-mobile @lg/pane:p-panel-padding"
  >
    <p class="text-body text-muted-foreground">
      {t('spoolbook.connection.about')}
    </p>

    {#if unread}
      <Alert variant="destructive" data-part="unread">
        <AlertDescription>{t('spoolbook.connection.unread')}</AlertDescription>
      </Alert>
      <div>
        <Button variant="secondary" onclick={read}
          >{t('spoolbook.tryAgain')}</Button
        >
      </div>
    {/if}

    {#if status?.setup}
      <Alert variant="warning" data-part="setup">
        <AlertTitle>{t('spoolbook.connection.setUp.title')}</AlertTitle>
        <AlertDescription>
          <p>{status.setup}</p>
          <p>{t('spoolbook.connection.setUp.where')}</p>
        </AlertDescription>
      </Alert>
    {/if}

    {#if paused}
      <Alert variant="destructive" data-part="paused">
        <AlertTitle>{t('spoolbook.connection.paused.title')}</AlertTitle>
        <AlertDescription>
          {t('spoolbook.connection.paused.body', {
            status: String(paused.status ?? ''),
            error: paused.error ?? '',
          })}
        </AlertDescription>
      </Alert>
    {/if}

    {#if status?.converting}
      <Alert variant="warning" data-part="converting">
        <AlertTitle>{t('spoolbook.connection.converting.title')}</AlertTitle>
        <AlertDescription>{status.converting}</AlertDescription>
      </Alert>
    {/if}

    {#if status}
      <div data-part="facts"><KeyValueList {rows} /></div>
      <div>
        <a
          class="text-sm font-medium text-primary underline-offset-4 hover:underline"
          href={host.pageHref('spools')}
        >
          {t('spoolbook.connection.openSpools')}
        </a>
      </div>
    {/if}
  </div>
</SettingsPane>
