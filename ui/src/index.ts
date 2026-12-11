// The bundle's entry. The app imports this file and calls what it default
// exports, handing it the one object a module receives.
import { defineModule } from '@prusa/connect-ui/slots';

import GramsCard from './cards/grams-card.svelte';
import ConnectionPane from './connection/connection-pane.svelte';
import PrinterSection from './printer/printer-section.svelte';
import { holdHost } from './host';
import SpoolsPage from './spools/spools-page.svelte';
import './styles.css';

export default defineModule((host) => {
  holdHost(host);

  // Held to `contributes` in module.yaml: a name the manifest does not
  // declare is refused at run time and the app drops this module.
  host.register.page('spools', SpoolsPage);
  host.register.settings('connection', ConnectionPane);
  host.register.deviceSection('tools', PrinterSection);
  host.register.card('grams', GramsCard);

  // The settings form's labels, in place of the ones made from the keys.
  host.describeSetting?.('spoolbook_url', {
    title: host.t('spoolbook.settings.address'),
  });
  host.describeSetting?.('library', {
    title: host.t('spoolbook.settings.library'),
  });
  host.describeSetting?.('token', {
    title: host.t('spoolbook.settings.token'),
  });
});
