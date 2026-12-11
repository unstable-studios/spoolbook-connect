<!--
  Pairing with a spoolbook library: a code to enter in spoolbook instead of
  a token copied into Settings, and Disconnect once paired. The token never
  reaches the page.
-->
<script lang="ts">
  import { untrack } from 'svelte';

  import {
    Alert,
    AlertDescription,
    AlertTitle,
    Button,
    ConfirmDialog,
  } from '@prusa/connect-ui/primitives';

  import { refusalText, type Api, type Pairing } from '../api';
  import { heldHost } from '../host';

  interface Props {
    routes: Api;
    /** Pairing changed: the status is read again. */
    onChange: () => void;
  }

  let { routes, onChange }: Props = $props();

  const host = heldHost();
  const t = host.t;

  let pairing = $state<Pairing | undefined>(undefined);
  let busy = $state(false);
  let failed = $state<{ title: string; text: string } | undefined>(undefined);

  const read = async () => {
    try {
      const before = pairing?.state;
      pairing = await routes.pairing(host.signal);
      if (before !== undefined && before !== pairing.state) onChange();
    } catch {
      // the status above says what's wrong; the section waits
    }
  };

  // read once on mount: read() reads pairing, which mustn't rerun this
  $effect(() => {
    untrack(() => void read());
  });

  // while a code is out, check every few seconds for the approval
  $effect(() => {
    if (pairing?.state !== 'pending') return;

    const every = setInterval(() => void read(), 3000);

    return () => clearInterval(every);
  });

  const act = async (title: string, what: () => Promise<unknown>) => {
    busy = true;
    failed = undefined;
    try {
      await what();
      await read();
      onChange();
    } catch (err) {
      failed = { title, text: refusalText(err, t) };
    } finally {
      busy = false;
    }
  };

  // an empty name falls back to the id
  const libraryLabel = $derived.by(() => {
    const name = pairing?.library_name ?? '';

    return name.length > 0 ? name : (pairing?.library ?? '');
  });

  // drawn as a link only when it's a web address (the module checks the host)
  const verifyHref = $derived(
    /^https?:\/\//.test(pairing?.verification_uri ?? '')
      ? pairing?.verification_uri
      : undefined,
  );

  const expires = (at: string | undefined) =>
    at
      ? new Date(at).toLocaleTimeString([], {
          hour: 'numeric',
          minute: '2-digit',
        })
      : '';
</script>

{#if pairing && pairing.state !== 'settings'}
  <section class="flex flex-col gap-3" data-part="pairing">
    <h3 class="text-sm font-semibold">{t('spoolbook.pairing.title')}</h3>

    {#if failed}
      <Alert variant="destructive">
        <AlertTitle>{failed.title}</AlertTitle>
        <AlertDescription>{failed.text}</AlertDescription>
      </Alert>
    {/if}

    {#if pairing.state === 'pending'}
      <p class="text-body">
        {t('spoolbook.pairing.enter', { host: pairing.host ?? '' })}
      </p>
      <p
        class="font-mono text-2xl font-semibold tracking-widest"
        data-part="code"
        aria-live="polite"
      >
        {pairing.user_code}
      </p>
      <p class="text-sm text-muted-foreground">
        {t('spoolbook.pairing.expires', { time: expires(pairing.expires) })}
      </p>
      <div class="flex flex-wrap gap-2">
        {#if verifyHref}
          <Button>
            {#snippet child({ props }: { props: Record<string, unknown> })}
              <a
                {...props}
                href={verifyHref}
                target="_blank"
                rel="noopener noreferrer"
              >
                {t('spoolbook.pairing.open')}
              </a>
            {/snippet}
          </Button>
        {/if}
        <Button
          variant="secondary"
          disabled={busy}
          onclick={() =>
            void act(t('spoolbook.pairing.notCancelled'), () =>
              routes.cancelPairing(),
            )}
        >
          {t('spoolbook.pairing.cancel')}
        </Button>
      </div>
    {:else if pairing.state === 'paired'}
      <p class="text-body">
        {t('spoolbook.pairing.paired', {
          library: libraryLabel,
        })}
      </p>
      <div>
        <ConfirmDialog
          title={t('spoolbook.pairing.disconnectTitle', {
            library: libraryLabel,
          })}
          description={t('spoolbook.pairing.disconnectBody')}
          confirmLabel={t('spoolbook.pairing.disconnect')}
          onConfirm={() =>
            void act(t('spoolbook.pairing.notDisconnected'), () =>
              routes.disconnect(),
            )}
        >
          {#snippet trigger({ props }: { props: Record<string, unknown> })}
            <Button {...props} variant="secondary" pending={busy}>
              {t('spoolbook.pairing.disconnectOpen')}
            </Button>
          {/snippet}
        </ConfirmDialog>
      </div>
    {:else}
      {#if pairing.ended === 'expired'}
        <p class="text-body">{t('spoolbook.pairing.expired')}</p>
      {:else if pairing.ended === 'denied'}
        <p class="text-body">{t('spoolbook.pairing.denied')}</p>
      {/if}
      <div>
        <Button
          pending={busy}
          onclick={() =>
            void act(t('spoolbook.pairing.notPaired'), () => routes.pair())}
        >
          {t('spoolbook.pairing.start')}
        </Button>
      </div>
    {/if}
  </section>
{/if}
