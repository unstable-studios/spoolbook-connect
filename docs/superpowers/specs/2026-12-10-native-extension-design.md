# spoolbook-connect as a native Connect extension

Status: design, for review. Date: 2026-12-10.
Repos: `unstable-studios/spoolbook-connect` (this one) and `unstable-studios/spoolbook`.
Builds on spoolbook-connect#37 (starts without settings, reports a not-configured state)
and spoolbook#572 (library ID and address shown outside the folded setup steps).

## Why

spoolbook-connect works, but it feels bolted on:

1. **Nothing in Connect leads to it.** Its setup is Connect's generic options form (paste a
   token, a library ID and a URL), and its only screen is a bare HTML page at
   `/api/v1/modules/com.github.aux.unstable-studios.spoolbook-connect/page`, linked from nowhere.
   Other extensions have their own settings tabs, sidebar pages and printer sections.
2. **Linking is one spool at a time, by typing** `brand/filament/spool`. With several colors of
   one filament and several open spools per color it's slow, and every spool is entered twice:
   once in Materials, once in Spoolbook.
3. **The page doesn't look like Connect.**

The goal: a person installs the module, clicks one button to connect a Spoolbook library, reviews
one screen that pairs everything they already have, and from then on adds a spool on whichever
side is at hand. With an OpenPrintTag (OPT) NFC tag on every spool (Mike's plan), linking needs
no screen at all.

## Goals

- Setup, status and spools live where Connect puts them for every extension: the module's own
  tabs under Settings, Extensions, a sidebar page, and a section on each printer.
- One click connects a library. No pasted token, library ID or URL.
- A spool is entered once. A spool added in Materials (by hand or by a printer reading its tag)
  gets a Spoolbook twin; a spool added in Spoolbook gets a Materials twin.
- Connecting to a library that already has spools (or a Materials shelf that already has spools)
  is one review screen, grouped by filament and color, approved in bulk.
- Matching uses identifiers, not typing: the tag's ID, the OPT material ID, the package GTIN.
- Every screen is drawn with Connect's own component library, in light and dark.

## Non-goals

- A CSV import or export. Matching plus the review screen replaces it. A CSV export as a backup
  can come later if wanted.
- Editing a spool's details (price, lot, location, notes) in Connect. That stays in Spoolbook;
  the Spools page links to it.
- A weigh-in in Spoolbook flowing back to Materials after the twin exists. Amount left flows
  Materials to Spoolbook, as today (Materials hears from the printer). See "What flows which way".
- Extending Materials' own pages. Its UI has no slots for other modules; we draw on our own.
- Spoolman or other bridges. `pkg/bridgekit` stays generic, but nothing here is built for them.

## Anti-goals (would make this a failure even if it works)

- The first connect to a populated library makes a mess: duplicates on either side, spools of
  the wrong color, or a long one-at-a-time chore.
- The module writes in bulk to Materials or Spoolbook without the person seeing what it will do
  first (the first connect), or silently later (anything it can't match must show up as a count
  that asks for attention, never be dropped or guessed).
- A second sync loop: twins created back and forth, or a delete on one side deleting on the other.

## Constraints (verified against sources)

Prusa Connect Local v0.1.0-beta.3 (`prusa3d/prusa-connect` at tag `v0.1.0-beta.3`):

- **UI contract.** A module declares `ui: {entry, library, contributes}` in `module.yaml` and ships
  a Svelte bundle built against `@prusa/connect-ui`. Slots include `pages` (sidebar entry, route
  `/m/<namespace>/<path>`, icon from `MODULE_ICONS`, which has `spool`), `settings` (tabs on the
  module's page under Settings, Extensions; the core's Settings tab, the options form, comes first
  when a module declares options, then the module's tabs, then the core's others), `device_section`
  (foot of a printer's Status tab), `device_card`, `device_tab`, `cards` (dashboard), `job_section`.
  A registration not declared in `contributes` makes the app drop the module.
  (`docs/src/content/docs/writing-a-module.md`, "Giving a module a page", "Where each contribution
  lands"; `frontend/src/lib/screens/extension-detail.svelte`.)
- **Styling.** The host page loads the theme tokens; the bundle ships only the Tailwind utilities
  its markup names (`docs/.../styling-a-module.md`). Texts live in `ui/src/locales/en.json`, read
  with `host.t`. The browser calls routes through `host.client` with the person's session; no
  token or `fetch` in the bundle.
- **The UI library is not on npm.** `@prusa/connect-ui`, `@prusa/connect` and
  `@prusa/frontend-standards` are built from the prusa-connect checkout (npm has only a `0.0.0`
  placeholder under that name). Out-of-tree modules resolve them from a checkout via pnpm
  overrides, or from the local registry `make registry-publish` fills (`writing-a-module.md`,
  "Where it goes").
- **Calling Materials.** A module names Materials under `require` and `calls`. A `routes.call`
  with no principal runs as the module (`sink:<instance>`); an approved `calls` entry lets it
  reach Materials' routes (`internal/app/resourcehost/calls.go`, `principalOf`). So the process can
  add spools to Materials in the background. To verify end to end in phase 3.
- **Materials' contract.** Its catalog is the OpenPrintTag database
  (github.com/OpenPrintTag/openprinttag-database), keyed by OPT UUIDs; packages carry a GTIN. It
  adds 1 to 100 identical spools at once (`POST /spools`), creates a spool by itself when a printer
  reads a tag (`source: printer`, `uuid` = the tag's instance UUID), and can merge a hand-added
  spool into the one a printer read (`POST /spools/{id}/merge`). Only its reads and events are its
  public contract (README, "For other extensions"); its writes may change in any release.
- **Spoolbook's catalog** is the Open Filament Database (OFD). A filament has colors (`Variant`,
  with `ofd`), a color has sizes (`Size`, with `codes`: GTINs, SKUs; and `ofd`), a spool names its
  color and size and may carry `tag` (an OPT instance UUID, from `openprinttag.ts`).
- **Spoolbook's token API** today is one route: update one spool
  (`POST /api/libraries/:id/spools/:brand/:filament/:spool`). No list, create or check route; #37's
  token check leans on that route's order of checks.
- **Connect has no way for a running module to report its own status** on the Extensions page
  (#37's PR body). Our own Connection tab is where status shows.

## Approaches considered

1. **A Svelte half on `@prusa/connect-ui` inside spoolbook-connect (chosen).** The module becomes
   "both" kinds: the Go process as today plus a bundle. Connect's own components draw it, so it
   looks native in light and dark, and it can use real settings tabs, a sidebar page and printer
   slots. Cost: a pnpm/Svelte toolchain against a library that isn't on npm, and a release that
   carries the bundle.
2. **Restyle the Go-rendered page.** Cheapest, but it still can't appear under Settings or in the
   sidebar, which is the main complaint. Dropped.
3. **Do the screens in Spoolbook's web app and link out from Connect.** Reuses Spoolbook's UI,
   but Connect still has nothing of its own, and the link-out is the "afterthought" feel again.
   Dropped.

Ownership of spool creation, also decided: neither side owns it alone. Spoolbook is the record
(purchases, lots, locations, history); Materials is what sits next to the printers. A spool may
start on either side and the module creates its twin on the other. "Materials creates all spools"
was rejected because a library already full in Spoolbook would have to be typed in again;
"Spoolbook creates all spools" because spools a printer reads from a tag appear in Materials on
their own.

First connect: the person reviews the plan before anything is written (Mike's choice). After that,
twins are created automatically and anything unmatched is counted on the Spools page.

## Design

### 1. Where things live in Connect

```
Sidebar ─ spoolbook (icon: spool)            page path: spools
  └─ Spools: every Materials spool beside its spoolbook twin, grouped by filament and color.
             What needs a decision is on top. The first-connect review is this page's first state.

Settings › Extensions › spoolbook
  ├─ Settings (options)       the core's form, first because the module declares options
  ├─ Connection               Connect to spoolbook / library name / last sent / updates waiting /
  │                           a refusal from spoolbook in words / Disconnect. Until phase 3 it
  │                           also lists the matching order (phase 1 folded Matching in here)
  ├─ Matching (phase 3)       its settings, the count of spools that need a decision (links to
  │                           Spools)
  └─ Connect's other tabs     Log, Permissions, …

Printer page › Status tab
  └─ spoolbook (device_section)   each tool: its spool, amount left, a link to it in spoolbook
```

`module.yaml` gains:

```yaml
ui:
  entry: ui/index.js
  library: '>=0.0.1 <1.0.0'     # what every upstream extension declares
  contributes:
    pages:
      - path: spools
        title: spoolbook
        icon: spool
    settings:
      - id: connection
        title: Connection
      # matching: phase 3, when it has settings
    device_section:             # phase 4
      - id: tools
        title: spoolbook
```

The Go-rendered `/page` (`internal/connect/page.html`, `GET/POST /page`) is deleted when the
Spools page replaces it. No aliases. The `/token` guard on link writes stays: the session is a
cookie, and Connect passes a module no header to check another site against. Every new
state-changing route (pairing, Disconnect, Apply) takes the same guard.

**Look.** Only `@prusa/connect-ui/primitives` (SettingsPane, Alert, Button, CopyField, tables,
selects as Materials and buddy3d use them) and the theme's utilities. Patterns to copy: Materials'
list and its search select (`extensions/materials/ui/src/materials-page`, `search-select.svelte`),
EasyPrint's settings pane, buddy3d's how-to tab. Copy follows `unst:ui-copy`.

### 2. Connecting a library (pairing)

"Connect to Spoolbook" replaces pasting three values. Shape: OAuth 2.0 device authorization
(RFC 8628), so the token never passes through the browser.

1. The Connection tab calls the module's `POST /pairing`. The process calls Spoolbook's
   `POST /api/pair` with the Connect server's name; Spoolbook answers a `device_code`
   (secret, kept by the process), a short `user_code`, a `verification_uri_complete` and an expiry.
2. The tab shows a button that opens `verification_uri_complete` in a new tab
   (`https://spoolbook.unstablestudios.com/app/pair?code=ABCD-EFGH`). The person signs in to
   Spoolbook if needed, sees "Prusa Connect on <server name> wants to send spool amounts and
   prints to a library", picks a library they can edit, and approves.
3. The process polls `POST /api/pair/token` with the `device_code` (at Spoolbook's interval) and
   receives a library token (`sbk_…`, the same kind Manage libraries creates, named after the
   server), the library ID, and the library's name. The tab, polling the module's
   `GET /pairing`, turns into the connected state.
4. The token and library ID are stored in the module's record store (`pairing` key), never
   returned by any route. The record store isn't encrypted: the token sits there in plain text,
   as Connect's other module secrets do. Disconnect revokes the token in Spoolbook
   (`DELETE /api/libraries/:id/tokens/self`), then deletes it. When the revoke can't reach
   Spoolbook, the module keeps a pending revoke and retries it, and the tab says the token is
   still live in Spoolbook until then.

**Against remote phishing (RFC 8628 §5.4).** Anyone can start a pairing with any server name
and send a person the approve link, so:

- The approve page never takes the code from the link alone: the person types the code shown on
  their Connection tab, or compares it with one the page shows beside it. `verification_uri`
  only, not `verification_uri_complete`.
- The page says the request didn't start in this browser, where it came from (IP, rough place)
  and how old it is.
- A code lives 10 minutes and is used once. Approving replaces nothing silently: when the library
  already has a paired server, replacing it is a second, explicit confirmation naming it.

**Limits on the routes that carry no token** (`POST /api/pair`, `POST /api/pair/token`,
`/app/pair`): a per-IP limit on starting a pairing, a cap on pending pairings, polling at the
answered interval with `slow_down` (RFC 8628 §3.5), and a lockout after failed codes. User codes
are 8 characters from a 20-letter alphabet without look-alikes. The install ID a server sends is
its own claim: it names the pairing, it proves nothing.

The `token`, `library` and `spoolbook_url` options stay, for an operator who sets them in
config. If `token` or `library` is set, the options win and the Connection tab says the operator
set them (no Connect button). `spoolbook_url` is also where pairing goes.

Status on the Connection tab comes from #37's setup check, moved onto a real route:
`GET /api/libraries/:id/token` in Spoolbook answers `{library: {id, name}, token: {id, name}}`
(401 when refused), replacing #37's `_check/_check/_check` probe. Tokens act as their maker and
have no role; once scopes exist (phase 3, spoolbook#575) it also answers the token's `scope`,
which is how the module learns whether it may list or create.

### 3. The OPT cross-reference in Spoolbook

Spoolbook's daily catalog build (`buildOfdCatalog`) also downloads the OpenPrintTag database ZIP
and joins it to OFD:

- An OPT **package** joins an OFD **size** on GTIN. That gives the size an `opt` package UUID and
  its color an `opt` material UUID.
- Colors still without one join on folded brand + material name + type + primary color (hex
  distance under a small threshold), and only when exactly one candidate matches.

The catalog keeps `opt` beside `ofd` at the color and size levels. A library's colors and sizes
gain an optional `opt` (OPT material UUID on `Variant`, OPT package UUID on `Size`), filled when a
filament is matched to OFD or imported, when an OPT tag is read onto a spool, and backfilled once
for existing libraries from their `ofd` IDs. It's never shown as a catalog to browse.

### 4. Matching a Materials spool to Spoolbook

Strongest first; the first rule that decides wins.

1. **Tag.** Materials `spool.uuid` (a printer-read spool's tag instance UUID) equals a Spoolbook
   spool's `tag`. Link. If that Spoolbook spool already has a twin that has no tag (made by hand
   before the tag was read), Materials' `POST /spools/{id}/merge` folds the hand-made twin into the
   tag one and the link moves.
2. **Color, exact.** Materials `material_uuid` (catalog source) equals a Spoolbook color's `opt`;
   or Materials `package_uuid` equals a size's `opt`; or the package's GTIN is in a size's `codes`.
3. **Color, by name.** Folded brand + material name + type + color hex within the threshold, one
   candidate only.
4. Otherwise: **needs a decision** (a picker on the Spools page), never a guess.

A color decides which Spoolbook color a Materials spool belongs to. Which Spoolbook spool is its
twin (when the color has several untwinned spools) is decided by closest amount left, and the
review shows the pairing so it can be changed.

### 5. Twins, after the first connect

- **New in Materials** (by hand, or a printer read a tag): matched as above. With a color found,
  the module creates the Spoolbook spool through Spoolbook's new create route and links it. With
  no Spoolbook filament for that color, Spoolbook creates the filament and color from OFD (via the
  OPT cross-reference) or, failing that, from Materials' fields (brand, name, type, color, density,
  diameter, weights). Without a color decision it waits on the Spools page.
- **Which Spoolbook spools are twinned:** every spool not finished or archived, sealed ones
  included (Mike's choice): Materials is the whole stock, so a printer reading a tag always finds
  its twin.
- **New in Spoolbook:** the module finds the Materials material by the color's `opt` (catalog
  material) or, without one, makes a Materials custom material from the color's fields, adds the
  spool (`POST /spools`, quantity 1), sets its amount left from Spoolbook (`PATCH /spools/{id}`),
  and links it. The module learns of new Spoolbook spools by reading a list route with the
  library's revision as a cursor, every 5 minutes and when the Spools page opens.
- **Used up / archived:** a Spoolbook spool marked finished archives its twin in Materials (reason
  `consumed`); a Materials spool archived sets `finished` on its twin. Neither side's delete
  deletes the twin; a deleted twin unlinks and shows on the Spools page.
- **No loops:** every create is written to the store as pending, keyed by the source spool, before
  it's sent (the outbox pattern in `pkg/bridgekit`), and a linked spool is never a candidate for a
  new twin. A spool the module itself created carries its link from the moment it exists.

**What flows which way after linking:** amount left, prints and on-printer stay Materials to
Spoolbook, as today. Archive/finished flows both ways. Amount left flows Spoolbook to Materials once,
when the module creates the Materials twin.

### 6. The first connect: one review screen

The review is the Spools page's state whenever the module has a working library and has not yet
applied (or dismissed) a first plan, however the library was set: by pairing or by the options.
After pairing, the Connection tab sends the person to it. The page opens on a plan, grouped by filament and color:

```
Prusament PLA · Galaxy Black   spoolbook 3 · Materials 1   link 1 · add 2 to Materials      [▸]
Polymaker PETG · Teal          spoolbook 2 · Materials 0   add 2 to Materials                [▸]
Prusament PETG · Orange        spoolbook 0 · Materials 2   add 2 to spoolbook                [▸]
Generic TPU · Red              no catalog match            add as a custom material [change ▾]
Elegoo PLA · White             used up                     skip
                                                          [ Apply 9 changes ]  [ Not now ]
```

- Each group's material is a searchable picker (Materials' catalog on one side, the library's
  colors on the other); changing it re-plans the group.
- Expanding a group shows the spool pairs (by amount left) and lets one be re-paired or skipped.
- Spools already linked are counted, not listed. Used up and archived spools are skipped.
- Apply runs on the process as a job (resumable after a restart; progress on the page), then shows
  what was done and anything that failed, with the reason and a retry.
- "Not now" leaves the plan; the Connection tab says how many spools wait for it.

Mike's own setup (both sides populated, linked one by one today) is the test case: existing links
are kept and counted, and the plan covers only what's unlinked.

### 7. Spoolbook's side

New, under `/api`, all checked as the token's library and role, rate-limited as today:

| route | purpose |
| --- | --- |
| `POST /api/pair`, `POST /api/pair/token`, page `/app/pair` | device pairing (section 2) |
| `GET /api/libraries/:id/token` | who this token is: library name, role (replaces #37's probe) |
| `DELETE /api/libraries/:id/tokens/self` | revoke this token (Disconnect) |
| `GET /api/libraries/:id/spools?since=<revision>` | filaments, colors (with `opt`, `ofd`, hex), sizes (codes), spools (id, color, size, tag, amount left, finished) |
| `POST /api/libraries/:id/spools` | create a spool, and its filament and color if missing, from an OFD/OPT reference or explicit fields; idempotent on a client key |
| catalog build | OPT download and join; `opt` on catalog colors and sizes |
| schema | optional `opt` on `Variant` and `Size`; filled from tags, OFD match and import; one backfill |

The existing update route keeps its shape. The bridge's own client (`pkg/spoolbook`) gains the
matching calls.

### 8. Build and release

- `ui/` in this repo: Svelte 5 + Vite, the same layout as Materials' `ui/` (index.ts registering
  `pages`/`settings`/`device_section`, `locales/en.json`, `styles.css` with the four directives).
- The `@prusa` packages come from a prusa-connect checkout at the tag the module targets
  (`v0.1.0-beta.3`), mapped with pnpm overrides; CI clones it, pinned by commit (see the review notes below).
- `scripts/release.sh` builds the bundle into the release beside the binaries, and the release
  tarball carries `ui/index.js`. echo-core's playbook may need a matching change if Connect wants
  `service.assets` declared for a local module (check when phase 1 deploys).
- CI adds the UI's lint, svelte-check and vitest, and the e2e run drives the Spools page against
  Connect's demo.

## Phases (milestones)

1. **Native shell.** The bundle, Connection tab (status from #37's setup check, the options still
   the way in), Spools page with today's linking done with searchable pickers instead of typed
   paths, the matching order on the Connection tab, `/page` deleted, build and release carry the bundle.
2. **Spoolbook groundwork** (Spoolbook repo). Token self route, list route, create route, OPT
   cross-reference in the catalog and the library schema, pairing endpoints and page.
3. **Pairing and twins.** Connect to Spoolbook, Disconnect, the matching ladder, automatic twins
   both ways, archive/finished both ways, the first-connect review and its job.
4. **Around the printer.** The printer section, a dashboard card (grams left by material), and
   writing OPT tags from Spoolbook (spoolbook#278) so existing spools link themselves.

Upstream asks to file with Prusa (not blockers): Materials' spool writes in its public contract;
a way for a module to report a status condition on the Extensions page.

## Calls made after the builder check (marked as the designer's, not Mike's)

- **One Connect server per library.** Spoolbook records which server a library is paired with
  (the pairing token's name and an install ID the module sends). Pairing a second server asks to
  replace the first, which revokes its token. Two servers twinning one library would duplicate it.
- **Phase order.** Phase 1's pickers need Spoolbook's list, so Spoolbook's token self route and
  list route move into phase 1 (Spoolbook issues in the phase 1 milestone); the rest of Spoolbook's
  work stays in phase 2.
- **Mike's install moves to pairing.** echo-core's playbook stops setting `token` and `library`
  once phase 3 ships (an echo-core issue); until then the options keep working and the review still
  runs because it doesn't depend on pairing.
- **Links follow moves.** Links keep naming `brand/filament/spool`. The list route reports
  spools that moved (Spoolbook's `moved_from`, the same resolution the update route uses), and the
  module rewrites those links in place before planning twins, so a merged or renamed filament never
  looks untwinned. No store migration.
- **Token scope.** Spoolbook's token table gains a scope. Tokens made by pairing get `bridge`
  (update, list, create); tokens made by hand under Manage libraries keep update only unless the
  person picks `bridge` when creating one. Existing tokens are update only, so nothing gains power
  silently.

## After the design review (2026-12-10)

An `unst:reviewer` pass over this document found the points below. The pairing points are in
section 2 above. These are still open:

- **Token scope ships with the list route (Mike's call).** Phase 1 lets every existing library
  token read the whole library through `GET /api/libraries/:id/spools` (spoolbook#580), which
  breaks "nothing gains power silently" above. Either the scope column (spoolbook#575) moves into
  phase 1 with the list route, so existing tokens stay update-only and a list needs `bridge`, or
  update tokens may read their library and this document says so.
- **Merging a hand twin into a tag-read spool is often refused.** Materials refuses a merge of
  anything but a manual spool into a printer spool of the same material
  (`materials/MERGE_REFUSED`), and a manual spool on a tool (`materials/SPOOL_ASSIGNED`). A twin
  made from a custom material never has the tag spool's catalogue material. Before phase 3: when
  the merge is refused, link the tag spool, archive the old twin with a reason, and carry its
  notes and place over.
- **Creating spools in Materials has no idempotency key.** `POST /spools` answers only `ids`. A
  crash after Materials commits and before the ids are stored makes a second spool on retry.
  Before phase 3: the create writes a marker (the Spoolbook path) in `notes` and a retry looks
  for it with `GET /spools` before sending again.
- **Custom materials belong to whoever made them.** Materials keeps a custom material only its
  caller sees. Twins made as `sink:<instance>` would sit on materials people can't see, and an
  Apply run as the person makes materials the module can't add spools to later. Pick one owner
  before phase 3.
- **The GTIN rung needs a catalogue read.** A Materials spool has `package_uuid`, not a GTIN:
  rule 2 reads it through `GET /materials/{uuid}` (a public read).
- **Reads share the token's write budget.** spoolbook#580 counts list reads against the same 30
  a minute as updates. Phase 1's one-minute cache stays well inside; phase 3's polling, page
  reads and creates may need a separate read budget.
- **The prusa-connect pin is bumped by hand.** `scripts/ui-deps.sh` pins the tag and its commit
  together and refuses any other commit; Renovate needs a custom manager for both, or the bump
  stays manual.

## Left to the builder

- Component choice within `@prusa/connect-ui` and the exact layout of each pane.
- The color-distance threshold and name folding for rule 3 (start from Spoolbook's `ofd-match.ts`).
- The job runner's shape for Apply, and its progress route.
- Poll intervals beyond the 5 minutes named here.
- Where `opt` backfill runs in Spoolbook (migration or catalog job).

## To verify while building

- A `routes.call` as the module (no principal) can `POST /spools`, `PATCH /spools/{id}` and
  `POST /custom-materials` on beta.3's Materials (phase 3, e2e against the demo). If not, Apply runs
  from the page as the person and background twins wait until someone opens the page.
- How custom materials made as the module show to people in Materials ("belong to the person who
  made them").
- Whether echo-core's config-declared instance needs `service.assets` written by hand.
