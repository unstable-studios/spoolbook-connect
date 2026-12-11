// The bundle's entry. The app imports this file and calls what it default
// exports, handing it the one object a module receives.
import { defineModule } from '@prusa/connect-ui/slots';

import ConnectionPane from './connection/connection-pane.svelte';
import { holdHost } from './host';
import MatchingPane from './matching/matching-pane.svelte';
import SpoolsPage from './spools/spools-page.svelte';
import './styles.css';

export default defineModule((host) => {
  holdHost(host);

  // Held to `contributes` in module.yaml: a name the manifest does not
  // declare is refused at run time and the app drops this module.
  host.register.page('spools', SpoolsPage);
  host.register.settings('connection', ConnectionPane);
  host.register.settings('matching', MatchingPane);
});
