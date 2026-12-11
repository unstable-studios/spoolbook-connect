<!--
  The Matching tab: the order in which a Materials spool and a spoolbook
  spool are taken to be the same spool.
-->
<script lang="ts">
  import { SettingsPane } from '@prusa/connect-ui/primitives';

  import { heldHost } from '../host';

  const t = heldHost().t;
</script>

<SettingsPane title={t('spoolbook.matching.title')} edged>
  <div
    class="flex max-w-3xl flex-col gap-3 p-panel-padding-mobile @lg/pane:p-panel-padding"
  >
    <p class="text-body">{t('spoolbook.matching.about')}</p>
    <ol class="text-body ms-5 list-decimal space-y-1" data-part="order">
      <li>{t('spoolbook.matching.tag')}</li>
      <li>{t('spoolbook.matching.material')}</li>
      <li>{t('spoolbook.matching.name')}</li>
    </ol>
    <p class="text-body">{t('spoolbook.matching.none')}</p>
    <p class="text-caption text-muted-foreground">
      {t('spoolbook.matching.now')}
    </p>
  </div>
</SettingsPane>
