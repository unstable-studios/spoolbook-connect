# Native phase 3: pairing and twins, implementation plan

> For agentic workers: implement task by task; each PR gets an `unst:reviewer` pass.

**Goal:** Connect a library with one button, then keep one twin of every spool on each side:
matched by tag, OPT ID, GTIN or name, created automatically after a first-connect review.

**Spec:** `docs/superpowers/specs/2026-12-10-native-extension-design.md` (sections 2 and 4–7,
"After the design review").

**Architecture:** Spoolbook gains the routes phase 2 named (a stack in that repo). The module
gains a pure matching package, a Materials writer, a twin planner both ways, a resumable Apply
job, pairing, and the review state of the Spools page (a stack in this repo).

## Global constraints

- Prusa Connect Local `v0.1.0-beta.3`; Materials' writes are not its public contract, so every
  write goes through one adapter (`internal/connect/materials.go`) and is covered by the e2e run.
- Never log or return the token (or a pairing `device_code`) in an error or an answer.
- No bulk write before the person has applied the first plan (Review later only hides the review,
  as the design's section 6 has it); after that, twins are
  automatic and anything unmatched is counted on the Spools page, never guessed or dropped.
- No loop: a linked spool is never a candidate for a new twin; a create is stored as pending,
  keyed by its source spool, before it is sent.
- A delete on one side never deletes the twin.
- UI copy follows `unst:ui-copy`; components only from `@prusa/connect-ui`; no `svelte/reactivity`
  (not in Connect's import map).

## Calls made while planning (the builder's, from the sources)

- **Custom materials are the module's.** A spool keeps a copy of its material's fields, and
  Materials lists a spool whose material the caller can't see as a `copy` row
  (`stock/list.go`, `listFrom`), so people still see twins on the module's custom materials.
  Every Materials write runs as the module (no principal), so background twins and Apply use the
  same owner. A no-principal `routes.call` passes no resource check (`resourcehost/calls.go`,
  `principalOf`); the e2e run confirms the writes.
- **Creates in Spoolbook are batched.** One request carries up to 50 spools, so Apply on a full
  shelf stays inside a token's 30 requests a minute.
- **Materials creates are found again by a marker.** `POST /spools` has no idempotency key. The
  module writes `spoolbook: <brand>/<filament>/<spool>` as the spool's first notes line, and
  before resending a pending create reads `GET /spools` for that marker.
- **A refused merge links the tag spool and archives the hand twin** (reason `other`, note
  "Replaced by the spool its tag reported"), carrying its location over.
- **Tokens:** Mike's call, any library token may read its library (Spoolbook 0.1.60); create follows the same
  rule until scopes (spoolbook#575).

## Spoolbook routes (the contract both stacks build against)

```
GET  /api/libraries/:id/spools          colors and sizes gain "opt" (OPT material / package UUID)
POST /api/libraries/:id/spools          {spools: CreateSpool[1..50]}
     CreateSpool = {key, target, remaining?, tag?, location?}
       key:    the bridge's id for the source spool ("materials/<id>"), ≤100 chars;
               the same key in the same library answers the spool it already made
       target: {color: "<brand>/<filament>", variant: "<color id>", size?: "<size id>"}
             | {opt: "<OPT material uuid>", package?: "<OPT package uuid>"}
             | {fields: {brand, name, material, color, hex?, density?, diameter?,
                         net_weight?, empty_weight?}}
     → 200 {revision, spools: [{key, path, created} | {key, error: {code, title}}]}
POST /api/libraries/:id/spools/:b/:f/:s  body gains finished?: boolean
POST /api/pair        {name, install}  → {device_code, user_code, verification_uri,
                                          expires_in, interval}
POST /api/pair/token  {device_code}    → 200 {token, library: {id, name}}
                                       | 400 {error: authorization_pending | slow_down |
                                                     expired_token | access_denied}
DELETE /api/libraries/:id/tokens/self  → 204
```

## Spoolbook stack (unstable-studios/spoolbook)

1. **#578 `opt` on colors and sizes.** Schema field, list route answers it, import and OFD match
   fill it. Test: list answers `opt` where set and omits it where not.
2. **#577 OPT cross-reference.** Catalog build joins OPT packages to OFD sizes on GTIN, then
   colors by folded brand, material, type and hex (one candidate only); one backfill of library
   colors and sizes from their `ofd`.
3. **#576 create route, and `finished` on update.** As above; idempotent on `key`; a missing
   filament or color is made from the catalog (via `opt`) or from `fields`.
4. **#579 pairing and self revoke.** RFC 8628 shape, with section 2's safeguards: code typed or
   compared on `/app/pair` (`verification_uri`, never `_complete`), origin and age shown, codes
   10 minutes and single use, 8 characters from a 20-letter alphabet, per-IP start limit, a cap
   on pending pairings, `slow_down`, lockout after failed codes, explicit replace of a paired
   server. The token is named after the server and the library records the install ID.

## spoolbook-connect stack

1. **#44 matching ladder.** `internal/match`: `Match(spool, library, catalogue) Decision`, rungs
   tag → OPT material → OPT package → GTIN → name and hex (one candidate) → needs a decision;
   `Pair(materials, spoolbook)` by closest amount left. Pure; table tests per rung, and a tie on
   rung 3 gives needs-a-decision.
2. **#46 Materials twins of Spoolbook spools.** Materials writer (`AddSpool`, `PatchSpool`,
   `CustomMaterial`, `Merge`, `FindByMarker`), the twin planner for Spoolbook spools, the poller
   (5 minutes and on page open), gated on the first plan being applied.
3. **#45 Spoolbook twins of Materials spools.** `pkg/spoolbook` `Create` (batched), the planner
   for Materials spools (from the spool event and the poll), tag merge with the refused-merge
   fallback.
4. **#47 archive and finished both ways.** Spoolbook finished → archive with reason `consumed`;
   Materials archived → `finished: true`; a lost twin unlinks and is counted.
5. **#43 pairing and Disconnect.** `POST/GET /pairing`, `POST /disconnect` (with the `/token`
   guard), the token in the record store, pending revoke retried; options win when set.
6. **#48 the review and Apply.** `GET /plan`, `POST /plan/apply` (a resumable job in the store),
   `GET /plan/job`, `POST /plan/dismiss`; the Spools page's first state; Mike's install
   (both sides populated, linked by hand) is the test fixture.
7. **#49** is drafted in `docs/upstream/` and not filed without Mike's OK.

## Review focus

- A library and a shelf that are both full and partly linked: existing links kept and counted,
  nothing planned twice.
- A restart between a create and storing its result, on either side: no second spool.
- A Materials spool on a printer tool: archive and merge are refused (`SPOOL_ASSIGNED`); the
  module waits, it doesn't loop.
- A Spoolbook spool merged or renamed while a create for it is pending: the link follows `moved`.
- Spoolbook down or the token refused mid-Apply: the job stops, says why, and resumes.
