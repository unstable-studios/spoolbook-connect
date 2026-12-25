# spoolbook-connect

A [Prusa Connect Local](https://github.com/prusa3d/prusa-connect) module
that keeps [Spoolbook](https://spoolbook.unstablestudios.com)'s spools in step
with Connect's Materials extension.

Materials already knows which spool is on which tool and how much it has
left, from the printer and the spool's NFC tag. This module passes that on to
your Spoolbook library:

- **Amount left.** When a linked spool's `remaining_weight_g` changes in
  Materials, Spoolbook's amount left for that spool follows. A spool counting
  down sends once it settles (2 minutes after its last change), not once per
  gram.
- **Prints.** When a print starts, the module notes each tool's spool and its
  amount left. When the print finishes or fails, each linked spool gets the
  print in its history: the file, date, tool and the grams it took (the drop
  in its amount left), sent together with the new amount so nothing comes off
  twice. A print that took nothing measurable, or whose spool was swapped
  mid-print, is recorded with 0 g. A cancelled print records no print; the
  spool's amount left is still sent.
- **On a printer.** When a linked spool goes on a tool (Materials'
  `materials.tool` event), Spoolbook marks it on that printer and tool, with
  the printer's name from Connect. When it comes off, the mark is cleared;
  where the spool is stored stays as it was. The module keeps each tool's
  last spool, so a swap sends both. Linking, relinking or unlinking a spool
  that is on a tool moves the mark to match. After a gap in the event stream
  the module reads the tools of every printer it has seen a spool on again;
  a printer it never saw a spool on, or one Materials lists no tools for
  (Materials' routes show only the printers the module may see, its events
  every printer), is caught up at its next tool change. A
  tool without a Spoolbook tool number (see Tool numbers), or a printer id
  over 100 characters, sends nothing (logged once).
- **A print whose settle never arrives** (a gap in the event stream, or the
  module down past Connect's event buffer) can't hold its spool's updates
  back. The module checks Connect's own record of the printer
  (`device.jobs`) whenever that spool reports, and every 5 minutes: if
  Connect's last print is this one and it ended, the print is recorded from
  that record; if the printer has another print or none, it is forgotten. A
  later print has to have started 30 minutes ago for that, as the settle can
  still be waiting behind an event that is tried again. It is also forgotten
  when the module gets the printer's next start. If Connect can't be asked, the
  bound is 48 hours. The linked spools of a forgotten print are
  read once more, so an amount held back for it still goes. A spool that has
  left its tool isn't held back.

- **Twins.** Every spool gets a twin on the other side: a Spoolbook spool
  gets a Materials spool, and a Materials spool, a printer's tagged one
  included, gets a Spoolbook spool, linked to each other. The first time,
  the Spools page opens on a review of what that would do, and nothing is
  written until you apply it (see Set up). After that the module makes each
  new spool's twin within 5 minutes, or when the Spools page opens. A spool
  used up in Spoolbook is archived in Materials (reason consumed), and one
  archived in Materials is marked used up in Spoolbook; bringing one back
  on either side leaves the other as it is.
- **Tags.** When a printer reads a spool's OpenPrintTag tag and Materials
  adds it as a new spool, a Spoolbook spool linked by hand to an untagged
  Materials spool of the same filament is moved onto it: the untagged one
  is merged into the tagged one, or archived when Materials won't merge
  (its location carries over).

Updates wait in the module's store until Spoolbook takes them, so a restart
or a network outage doesn't lose them. Some are dropped on purpose (see
Delivery). Each print has a fixed id (SHA-256 of the printer, job, the job's
start time and tool), so a retry or a replayed event never counts a print
twice, and a job number a printer reuses after a reset is a new print.

Each amount says since when the spool had it, and each print when it ended
(`at` and `print.at`). Both stay the same however long the update waits.
Spoolbook 0.1.95 and later use them, so an amount that arrives late doesn't
replace one set or weighed in Spoolbook since; an older Spoolbook ignores them.
The amount after a print is dated by the print's end, or by Materials' own
event where that told of the same amount later. A new Spoolbook spool's amount
is dated by when Materials was read for it, and one Materials told of since
goes once the spool is linked.

**Grams and timing.** A settled print is handed to a worker, so the event
stream never waits on it, and it is kept in the store until its updates are
queued (a restart picks it up again). The worker reads the tools every 10 s
until the weights have settled, because Materials may still be counting the
last of the print. A read counts as settled at once when it matches the
amount Materials' own spool event reported after the print ended. Otherwise
the weight has to move since the first read and then read the same twice,
or 2 minutes have to pass. Materials reports once per whole gram, so a print
that took under a gram waits the 2 minutes. If Materials doesn't answer, it
retries with backoff for up to 24 hours, then drops the print and logs it.
Once a print is settled, each linked spool is read once more, and an amount
left that was held back while it settled goes out. If Materials doesn't answer
that read, it is tried again for up to 24 hours, also after a restart.

A settle stuck in that backoff reads the weights only once Materials
answers. If the printer has started another print by then, the grams can
include some of that print's filament. The amount left is still Materials' own.
What is left of that race: filament Materials counts more than 2 minutes after the print
settled, or a purge or unload in that window, lands in the next amount left
rather than in the print's grams. Either way Spoolbook ends up with Materials'
amount left, unless the spool was weighed or its amount set there since; only
how the grams are split between the print and the spool's other use can be off.

A print's start needs Materials too, for the weights it starts with. While
Materials doesn't answer, the start is tried again for 10 minutes after the
print started, and for at least 2 minutes. If Materials or Connect refuses
the read, that is 30 seconds. Then the print is skipped, and the log names
the printer and the print: its grams aren't recorded, only the spool's
amount left. An outage is waited for once: after a skip, each further start
gets 5 seconds, until one works or Materials sends an event.

Everything behind a start that is tried again waits. Connect queues up to
1 MB of this module's events meanwhile, which is over a thousand. A start
handled late has its weights read late, so its print comes out short by what
it had used until then. If the print is over by then, its grams aren't known:
the log says so, and only the amount left is sent. A module that was down for
a whole print sends that too, if Connect still has the print's events: it
keeps a printer's last 32 lasting events, or 32 KB, of any type, and replays
none of them once there were more.

Design: [Spoolbook's spike](https://github.com/unstable-studios/spoolbook/blob/main/docs/spikes/prusa-connect-local.md),
issue unstable-studios/spoolbook#239.

## Requirements

- Prusa Connect Local 0.1.0-beta.3 or later, with a record backend declared
  under `resources.db` (the module keeps its links and queue there).
- The Materials extension (`github.com/prusa3d/materials`), 0.2.5 or later.
- A Spoolbook library you can edit, on a Spoolbook that answers who a token
  is and lists a library's spools (`GET /api/libraries/:id/token` and
  `GET /api/libraries/:id/spools`, unstable-studios/spoolbook#573 and #574).

## Install

Connect installs a module from a release: a directory, or a `.tar.gz` of
one, holding `module.yaml`, a binary per platform, the browser half under
`ui/` and `checksums.txt`.
Download `spoolbook-connect_<version>.tar.gz` from this repository's
[releases](https://github.com/unstable-studios/spoolbook-connect/releases)
(linux/amd64, linux/arm64 and darwin/arm64), then on the Connect machine:

```sh
prusa-connect module add github.com/unstable-studios/spoolbook-connect@0.1.0 \
  -from spoolbook-connect_0.1.0.tar.gz -approve
```

The install prints what the module asks for. Read it before you run it with
`-approve`:

- `observe` (as the viewer role on the organization) to follow the printers'
  print events, read each printer's current print, and the Materials events.
  An open print counts as Connect's print only when both its job id and its
  start time match, so a job id used again can't be taken for an older
  print.
- Calls to Materials' routes (`GET /printers/tools`, `GET /spools`).
- Connections to the host in `spoolbook_url` only.

To install from the Extensions page instead, name the unpacked release under
`core.modules_local` (see Connect's "Writing a service module" docs).
Restart Connect if it was running.

Building it yourself: `sh scripts/ui-deps.sh` once, then
`sh scripts/release.sh` writes `release/` and the `.tar.gz` (needs the Go
version in `go.mod` or later, Node 22.13 or later and pnpm 11).

## Set up

1. **Pair with a library.** Open the **Connection** tab, beside Settings
   under Settings, Extensions, Spoolbook, and select **Pair with Spoolbook**.
   It shows a code: select **Open Spoolbook**, enter the code there and pick
   the library. The tab notices the approval within a few seconds and starts
   sending. The code lasts 10 minutes. The token the module gets is kept in
   its store and never shown; Spoolbook lists it under the library's API
   tokens as "Prusa Connect Local". **Disconnect…** stops sending, deletes the
   token in Spoolbook (retried until Spoolbook answers) and keeps the links,
   for pairing again. Pairing talks to `spoolbook_url`, which is
   `https://spoolbook.unstablestudios.com` unless you run your own.
2. **Or enter a token instead.** Make one in Spoolbook under Manage
   libraries, API tokens, with **Access** set to “Update, list and add
   spools”, and enter it with the library id under Settings, Extensions,
   Spoolbook, Settings (or in the instance's `config:` block). A token with
   any other Access can't list the library: the Spools page and the
   Connection tab say so, and nothing is linked or twinned.
   **Set up Prusa Connect** in Spoolbook's API tokens card copies the
   library id and address:

   | option | what | default |
   | --- | --- | --- |
   | `token` | a library token (stored as a secret) | none |
   | `library` | the library id | none |
   | `spoolbook_url` | `https://spoolbook.unstablestudios.com` unless you run your own | `https://spoolbook.unstablestudios.com` |

   Settings win: while a token is entered, pairing is off, and removing it
   brings it back. A library id alone is ignored. Connecting to a different library than last time clears the
   links, the updates waiting and the twins, and the first sync is reviewed
   again. None is required, so the
   module starts on a fresh install and the **Connection** tab and
   `GET /status` (`setup`) say what to do.

   Either way, the module then asks Spoolbook who the token is
   (`GET /api/libraries/:id/token`), writing nothing, and shows the
   library's name on the Connection tab.
   A wrong token or library, an address that redirects, or one that isn't
   Spoolbook shows there the same way, until Spoolbook takes the token. It
   checks again within 5 minutes while Spoolbook can't answer, and on the
   pause schedule below while it refuses. Delivery doesn't wait for the
   check: a refused token pauses the queue as under Delivery.

3. **Review the first sync.** Open **Spoolbook** in Connect's sidebar. It
   opens on the first sync: every spool not yet linked, grouped by color,
   with what Apply does for each. Spools are matched in this order, each
   rule only where the one before it found nothing:

   1. the OpenPrintTag tag a printer read, against the tag a Spoolbook spool
      holds;
   2. the OpenPrintTag material, or its package, against the one a Spoolbook
      color names;
   3. the barcode (GTIN) of Materials' package, against a Spoolbook size's;
   4. brand, material and a near color (RGB distance 60 or less), when only
      one Spoolbook color fits.

   Within a color, spools pair by the closest amount left. Spools left over
   are added to the other side: a Spoolbook spool goes into Materials on its
   OpenPrintTag material where its color names one, or on a custom material
   the module makes (one per color, kept by the module). A Materials spool
   goes into Spoolbook in its matched color, or a new color from its
   OpenPrintTag material. One no rule places waits for you to pick its
   color or add it as a new one. Skip leaves a spool out. **Review later** hides
   the review and makes nothing; **Review sync** brings it back. Apply runs
   in the background with progress, survives a restart, and lists anything
   that failed (retried on the next sync).

   After that, the page lists Materials' spools grouped by filament and
   color, the ones still to link first, and you can link or unlink any
   spool by hand: pick each one's Spoolbook spool from the list beside it.
   Spools of the same brand and a near color come first, and spools already
   linked or used up are left out. When no Spoolbook spool is free,
   **Create in Spoolbook** adds that one spool as a sync would (the color it
   matched, or what Materials knows of it) and links it. A link whose
   Spoolbook spool was merged or renamed says where it went. The same is
   available as JSON:

   ```sh
   M=http://prusa-connect.local:8080/api/v1/modules/com.github.aux.unstable-studios.spoolbook-connect
   A="Authorization: Bearer $PCL_TOKEN"
   curl -H "$A" $M/spools
   curl -H "$A" $M/library
   T=$(curl -s -H "$A" $M/token | sed 's/.*"token":"\([0-9a-f]*\)".*/\1/')
   curl -H "$A" -H 'Content-Type: application/json' -X PUT "$M/links/12?token=$T" \
     -d '{"brand":"prusament","filament":"pla-galaxy-black","spool":"a1b2"}'
   curl -H "$A" -X DELETE "$M/links/12?token=$T"
   curl -H "$A" -H 'Content-Type: application/json' -X POST "$M/spools/12/create?token=$T" -d '{}'
   curl -H "$A" $M/plan
   curl -H "$A" -H 'Content-Type: application/json' -X POST "$M/plan/apply?token=$T" -d '{}'
   curl -H "$A" $M/plan/job
   curl -H "$A" $M/pairing
   curl -H "$A" -H 'Content-Type: application/json' -X POST "$M/pairing?token=$T" -d '{}'
   curl -H "$A" -H 'Content-Type: application/json' -X POST "$M/disconnect?token=$T" -d '{}'
   curl -H "Authorization: Bearer $PCL_TOKEN" $M/status
   ```

   `GET /status` shows what to fix in Settings (`setup`), the library, the
   updates waiting to go, each with its last error, and the prints in
   progress. `GET /library` is the library's spools, read from Spoolbook at
   most once a minute.

4. **On each printer.** A printer's Status tab ends with a **Spoolbook**
   section: each tool in use, the spool on it, the grams Materials has left on
   it, and **Open in Spoolbook** for a linked spool (**Link spool** opens the
   Spools page for one that isn't). A tool is in use when Materials has a
   spool on it or the printer reports it selected or loaded, so a CORE One that
   reports eight heads shows one. **Assign spool** opens Materials' Tools tab
   for a tool with no spool. `GET /printers/{device_id}/tools` lists every
   tool Materials knows, as JSON. It reads Materials, not Spoolbook: on
   opening, and again when Materials tells of a change to the printer's tools
   or their spools, such as grams used while it prints.

5. **On a dashboard.** Add the **Filament left** card: the grams left in the
   library by material, over the spools not used up. It reads the library
   when the dashboard opens, from the cache the Spools page reads.

## Upgrading and downgrading

On every start the module rewrites the links and queued updates an older
release stored (`vendor` became `brand`, `materials_spool` became
`outside_spool`; `GET /links` and the answers of `PUT /links/{id}` use the new
names). Nothing is lost and nothing needs doing. While a record can't be
converted, nothing is sent and `GET /status` says why in `converting`.

Rolling back to 0.2.x keeps the links: it reads a rewritten link as Materials
spool 0 and never writes it, so they work again after you upgrade. A link you
change while on 0.2.x is converted at the next start of a newer release. What
a rollback costs:

- Every update the newer release had queued is dropped: amounts, prints
  with the grams each used, tool loads and unloads, and spools marked used up.
  0.2.x finds no brand in them and drops them. No later weight change brings
  a dropped print back.
- Spools linked before the rollback don't sync while on 0.2.x. It queues each
  of their updates for a spool with an empty brand, and drops it when it's
  due. Prints made on 0.2.x are lost. Link a spool again on 0.2.x to sync it.
- After you upgrade again, a dropped amount goes again only once the weight
  changes: the link still holds the amount last queued before the rollback.

Rolling back to 0.3.8 or an older 0.3.x drops nothing: it sends what is queued
without the times, so Spoolbook dates each as it arrives. An update queued by
0.3.8 or older has no time and goes without one after the upgrade. A later
amount for the same spool from before that one arrived is sent with the time it
arrived. With its own it would look older: Spoolbook would leave it out, or take
the earlier one's print off it again.

## Delivery

- Retries with backoff (30 s doubling to 1 h) on 5xx, 409 (a conflict, or a
  library with problems to fix in the app) and network errors.
- On 429, nothing goes until the `Retry-After` (capped at 1 h): the limit is
  the token's, not the spool's.
- On 401 (the token was revoked or rotated, or its maker is no longer an
  editor), 403 (a library limit or role) or a redirect (`spoolbook_url`
  moved), the whole queue pauses: 15 minutes, doubling to 6 hours. Nothing
  is dropped. `GET /status` and the Connection tab show why while it holds. It
  resumes when a send works, or when the module starts with different
  settings (url, library or token); a restart with the same settings keeps
  the pause and its wait.
- On 404 (no such spool, perhaps linked before it was made in Spoolbook),
  that spool's updates are kept and tried every 1 to 6 hours. After 7 days
  they are dropped and logged.
- Gives up on 400, 413 and 422, logging each once: the update doesn't fit. An
  amount or a print refused with a 400 is first sent again without its time:
  Spoolbook refuses one more than 5 minutes ahead of its clock. A new spool
  Spoolbook calls invalid is sent again the same way.
- Spoolbook answers 200 and keeps its own amount when the spool was weighed or
  its amount set since. That is logged and not sent again.
- The times are this machine's clock, in UTC. If it runs behind, Spoolbook
  can take a new amount for one from before the spool was last weighed, and
  leave it out. Keep the clock synced (NTP).
- A queued record that can't be read is moved aside to `bad/` in the store
  and logged; the rest still goes.
- A spool's updates go in order: a newer amount left waits behind an older
  print that hasn't gone yet.
- A spool keeps one queued load, the latest, and one queued unload per
  printer and tool, so coming off one tool never hides coming off another.
  They go in order; Spoolbook keeps the latest load and clears only the tool
  an unload names. A replayed change older than the one queued is dropped.
- Requests time out after 30 s, never follow a redirect, and the token never
  appears in a log line or an error.

## What's verified, and what isn't

Checked against the SDK and Materials source at Connect `v0.1.0-beta.3`, and
run end to end (`e2e/run.sh`, which clones Connect core `v0.1.0-beta.3`)
against Connect's own demo server with Materials installed and a stand-in for
Spoolbook:

- The manifest parses with the SDK's own parser (`manifest.Parse`), and the
  route document with the host's (`routesapi.ParseFragment`); both are tests.
- `prusa-connect module add` installs it with `-approve` and `-settings`, the
  host starts it, sends the settings, serves its routes, and the module
  subscribes to `device.job.started`, `device.job.settled`,
  `materials.spool` and `materials.tool`.
- `job.*` events name the printer in the envelope's `subject`
  (`device:<id>`), as Materials itself reads it, and `routes.call` to
  Materials' `/printers/tools` and `/spools` works as the module itself and
  for the person signed in.
- The browser half's Spools page, tabs, printer section and card, in Chromium
  against a stub host (`ui/`, `pnpm run check`), and the host installing the
  bundle.
- Prints reach Spoolbook with the token, file name, date, tool and print id;
  an amount left set in Materials reaches Spoolbook after the delay.

Not verified yet:

- **Pairing against Spoolbook.** Built against Spoolbook's device pairing
  (unstable-studios/spoolbook#597) and tested against a stand-in; not yet
  run against Spoolbook itself.
- **Writes to Materials.** The module adds, archives and merges Materials
  spools and adds custom materials through `routes.call` as itself. Read
  from Connect's source (a call without a person runs as the module, with no
  resource check); not yet run against the demo.

- **Grams.** The demo's simulated printers report no filament use, so
  Materials' weights never drop there and every demo print went with 0 g.
  The drop in `remaining_weight_g` on a real printer (odometer or NFC tag)
  is the design, not yet seen.
- **The pages in Connect's own app.** The bundle is tested against a stub
  host, not yet drawn by a real Connect. Writes (`PUT` and `DELETE` on
  `/links`) take a token from `GET /token` as `?token=`, bound to the person
  Connect says is asking (an HMAC with a key kept in the store), and `PUT`
  takes only `Content-Type: application/json`: Connect passes a module no
  cookie, `Sec-Fetch-Site` or custom header to check. A token carries its
  key's epoch; the key is replaced every 30 days and the one before it is
  still accepted for a day. A request with no signed-in person is refused
  ("Sign in to Connect").
- **Not-configured state on the Extensions list.** Connect shows the host's
  state for an instance (running, failed) there and nothing a module writes,
  so a module with no token shows as running; the Connection tab and
  `GET /status` say what to enter.
- **Egress from an option.** `egress: option: spoolbook_url` is the declared
  form and parses; whether Connect enforces it at run time isn't known.
- **Tool numbers.** As PrusaSlicer numbers filaments: `e` or `e.0` is tool
  e, `0.s` (an MMU on the one extruder) is tool s. Anything else (an MMU on
  a later tool) is sent without a tool number, logged once.
- **Real Spoolbook.** Tested against Spoolbook's handler code and a stand-in,
  not yet against spoolbook.unstablestudios.com.
- **Tool changes.** `materials.tool` and `device.get` (the printer's name)
  are read as the SDK and Materials' README describe them; neither has run
  end to end yet. Spoolbook takes `loaded` and `unloaded` only from the
  release that adds `on_printer` (unstable-studios/spoolbook#404); an older
  one answers 400, and the change is dropped and logged.
- **Marketplace.** Not published there; Connect's license terms (OCL with
  the NoSaaS addendum) are to be read before listing it.

## Development

```sh
podman run --rm --pull=newer -v "$PWD":/src:Z -v gomod:/go/pkg/mod -w /src docker.io/library/golang:1.27 go test ./...
```

- `main.go`: the SDK glue (handshake, settings, event stream, routes).
- `internal/bridge`: Connect's events to Spoolbook updates, and settling a
  print's grams.
- `internal/connect`: the record store, Materials' routes, the event
  dispatcher and this module's routes.
- `internal/setup`: reads the settings and checks the token with Spoolbook,
  each problem as a sentence saying what to fix.
- `pkg/spoolbook`: the HTTP client for Spoolbook's token API.
- `pkg/bridgekit`: what any Spoolbook bridge shares: the store interface, the
  links, the outbox, the fixed print ids and `Migrate`, which converts records
  older releases stored. No SDK imports, so another
  bridge (Spoolman, OctoPrint) can import it.
- `ui/`: the browser half (Svelte 5 on `@prusa/connect-ui`): the Spools
  page, the Connection tab, the printer section and the dashboard card. `client/` is its client for
  this module's routes, generated from `openapi.json` by Connect's
  `generate-client-sdk -module`. Connect's `@prusa` packages aren't on npm:
  `sh scripts/ui-deps.sh` clones Connect at the tag into `.prusa-connect/`
  and builds them, then `sh scripts/ui-build.sh check` runs the checks and
  builds `ui/dist`. The lint, format and TypeScript settings
  (`@prusa/frontend-standards`) come from GitHub instead, at the same commit,
  so `ui/pnpm-lock.yaml` updates without the checkout: moving to another
  Connect tag changes the commit in `scripts/ui-deps.sh` and in
  `ui/pnpm-workspace.yaml`. `svelte`, `@sveltejs/vite-plugin-svelte`, `eslint`,
  `prettier`, `tailwindcss` and `typescript` in `ui/package.json` move with the
  tag too, to the versions Connect's packages pin: `renovate.json` keeps
  Renovate off them.
- `e2e/`: the end-to-end run against Connect's demo.

The SDK is the Go module `github.com/prusa3d/prusa-connect/sdk`, fetched by
its `sdk/v0.1.0-beta.2` tag; no checkout or `replace` is needed.

### A release without its files

The Release Please run creates the release, then its `assets` job builds the
archive and uploads it. If that job failed for a passing reason, re-run its
failed jobs.

If it failed with `ERR_PNPM_TARBALL_INTEGRITY` on
`@prusa/frontend-standards`, the bytes differ from the ones the lockfile
recorded for GitHub's archive of Connect's commit. A re-run builds the same
lockfile, so fix it and release again:

1. Check the archive's files and get its checksum:

   ```sh
   rm -rf .prusa-connect && sh scripts/ui-deps.sh   # a fresh checkout, verified by commit
   COMMIT=$(sed -n 's/^COMMIT=//p' scripts/ui-deps.sh)
   tmp=$(mktemp -d)
   curl -fsSL -o "$tmp/connect.tar.gz" "https://codeload.github.com/prusa3d/prusa-connect/tar.gz/${COMMIT:?}" &&
     tar -xzf "$tmp/connect.tar.gz" -C "$tmp" &&
     diff -r "$tmp/prusa-connect-$COMMIT/packages/standards" .prusa-connect/packages/standards &&
     openssl dgst -sha512 -binary "$tmp/connect.tar.gz" | openssl base64 -A
   ```

   It prints the checksum only when the files match. If `diff` lists a
   difference, stop: the archive isn't the commit.
2. Put it after `sha512-` in that package's `integrity` in
   `ui/pnpm-lock.yaml`. Edit it by hand: pnpm's `--update-checksums`, which
   the error suggests, leaves a GitHub archive's checksum as it was.
3. Merge it as a `fix(deps):` pull request, then merge the release pull
   request that follows. The new release has the files; the empty one stays
   empty.

## License

OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1, the same terms as Prusa Connect,
which this module is built on. In short (the full texts in [LICENSE](LICENSE)
are what count):

- Non-commercial use: use, change and share it. Anything you distribute
  that's derived from it stays under these terms and keeps the
  "built on" attribution.
- A business may use it internally, but may not copy, sell or offer it (or
  its API) as a service to others without a separate license.
- A business with more than €1M in yearly revenue needs a separate license
  even for internal use.

For a license, contact Unstable Studios; parts that come from Prusa Connect
are Prusa Research's to license. Versions 0.1.1 and earlier were released
under the MIT License.

Built on Prusa Connect by Prusa Research.
