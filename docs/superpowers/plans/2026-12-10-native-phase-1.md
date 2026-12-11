# Native phase 1 (shell) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** spoolbook-connect gets a browser half on Connect's UI library: a sidebar Spools page that links spools with searchable pickers, and Connection and Matching tabs under Settings, Extensions. The Go-rendered `/page` goes away.

**Architecture:** spoolbook gains two token routes (who a token is; a library's spools for a bridge). The module's process proxies the library list to its own route, so the browser never sees the token; the Svelte bundle calls the module's routes through `host.client` with a client generated from `openapi.json`.

**Tech Stack:** Go (module process, SDK `sdk/v0.1.0`), Svelte 5 + Vite + Tailwind 4 on `@prusa/connect-ui` built from `prusa3d/prusa-connect` at `v0.1.0-beta.3`; spoolbook's Hono worker and `@spoolbook/core` (TypeScript, vitest).

**Spec:** `docs/superpowers/specs/2026-12-10-native-extension-design.md`. Issues: spoolbook#573, spoolbook#574; spoolbook-connect#39, #40, #41, #42.

## Global Constraints

- Builds on spoolbook-connect#37 (`feat/not-configured-state`): branch from it, PR base is that branch until it merges.
- Never log or return the token in an error or a route body (CLAUDE.md).
- No backwards compatibility: delete `page.html`, `GET /page`, `POST /page` and `render`; replace `Client.Check` and its `_check/_check/_check` probe with `Client.Self`; update every caller, the README, CLAUDE.md and `openapi.json`.
- Every text a person reads in the bundle is a key in `ui/src/locales/en.json`, read with `host.t`; copy follows `unst:ui-copy`. US English.
- `contributes` in `module.yaml` and the `host.register.*` calls in `ui/src/index.ts` match one to one.
- The `@prusa` packages come from a prusa-connect checkout at `v0.1.0-beta.3`, via pnpm `overrides` in `ui/pnpm-workspace.yaml` and `client/`; never from npm.
- Go runs in podman (`docker.io/library/golang:1.27`); Node 22.12+ and pnpm on the host.
- spoolbook token routes: same rate limit, `fail()` shape and `TOKEN_FORMAT` check as the update route.

## Review Focus

1. **A library too big for one answer** (hundreds of spools, long names): the list route stays under the worker's limits and the picker stays usable. Test: a 500-spool library lists in one answer and the picker filters it.
2. **Settings not entered or refused**: the Spools page and Connection tab say what to fix instead of erroring. Test: `GET /library` answers `409 spoolbook-connect/not-set-up` with the setup sentence; the page shows it.
3. **A link to a spool that moved in spoolbook** (merge or rename): the row shows the spool's new path, not "not found". Test: the list's `moved` entries map an old link path to the new one in `GET /library`'s rows.
4. **A link whose Materials spool is gone**: the row still shows with Unlink. Test: existing `rows()` behavior kept; page test renders it.
5. **spoolbook down**: the page lists Materials spools and links, and the picker says spoolbook can't be reached. Test: `GET /library` answers `502 spoolbook-connect/spoolbook` when the list call fails; the page keeps the table.

---

### Task 1 (spoolbook): who a token is

**Files:** Modify `apps/web/src/worker/routes/library-tokens.ts`, `apps/web/src/shared/token-api.ts`, `apps/web/src/worker/routes/library-tokens.test.ts`, README (token API section).

**Interfaces — Produces:** `GET /api/libraries/:id/token` → `200 TokenSelf = { library: { id: string; name: string }; token: { id: string; name: string } }`; 401 `unauthorized` as the update route words it.

- [ ] Test `answers the library and the token` (200 body equals the shape above, `used_at` not touched) and `refuses another library's token` (401).
- [ ] Run `pnpm vitest run apps/web/src/worker/routes/library-tokens.test.ts`; expect the two new tests to fail.
- [ ] Implement the route in `tokenSpoolRoutes()` before the spool routes, reusing `tokenAccess`, the rate limit and `getRow` (library name from the row/manifest the libraries route already reads).
- [ ] Tests pass; commit `feat(api): say who a library token is`.

### Task 2 (spoolbook): a library's spools for a bridge

**Files:** Create `packages/core/src/bridge-library.ts` + `.test.ts` (export from `index.ts`); modify `library-tokens.ts`, `token-api.ts`, their test, README.

**Interfaces — Produces:**

```ts
interface BridgeLibrary {
  revision: number;
  filaments: {
    id: string; brand: string; name: string; material: string; ofd?: string;
    colors: { id: string; name: string; swatch?: string[]; ofd?: string;
              sizes: { id: string; net_weight?: number; codes?: string[]; ofd?: string }[] }[];
    spools: { id: string; color?: string; size?: string; tag?: string; remaining?: number;
              net_weight?: number; finished?: string; location?: string; lot?: string }[];
  }[];
  moved: { from: string; to: string }[];   // "<brand>/<slug>/<spool>" paths
}
function bridgeLibrary(lib: Library, revision: number): BridgeLibrary
```

`GET /api/libraries/:id/spools?since=<n>` answers `BridgeLibrary`, or `{ revision, unchanged: true }` when `since` equals the revision. `moved` lists every spool `moved_from` path and every spool of a filament merged away (`filament.moved_from`), each to where `movedSpool` resolves it.

- [ ] Core tests: shape from a fixture library with two filaments, colors with sizes and codes; `net_weight` from `spoolStock` resolution; `moved` for a renamed spool and a merged filament; archived filaments left out.
- [ ] Route tests: 200 full answer; `since` equal gives `unchanged`; wrong token 401; a library with problems 409 `library_invalid`.
- [ ] Implement; tests pass; commit `feat(api): list a library's spools for a bridge`.
- [ ] Open the spoolbook PR (`Closes #573`, `Closes #574`) with an `unst:reviewer` pass.

### Task 3 (connect): the client speaks the new routes

**Files:** Modify `pkg/spoolbook/client.go`, `client_test.go`; `internal/setup/setup.go`, `setup_test.go`.

**Interfaces — Produces:** `func (c *Client) Self(ctx) (Self, error)`; `func (c *Client) Library(ctx, since int) (Library, error)` with Go types mirroring Task 1 and 2 (`Library.Unchanged bool`). `Check` deleted; `internal/setup` calls `Self` and keeps its messages (refused, unreachable, "doesn't answer like spoolbook" for 404/405/non-JSON). `Self`'s library name is kept for the status.

- [ ] Tests: `TestSelf` (200 decodes; 401/403 refused; 5xx and 429 retry; 404 not spoolbook; token never in an error), `TestLibrary` (decodes; `since` sent; `unchanged`).
- [ ] Implement, run `go test ./...` in podman; commit `feat(spoolbook): read who the token is and the library's spools`.

### Task 4 (connect): routes for the bundle, `/page` deleted

**Files:** Modify `internal/connect/routes.go`, `connect_test.go`, `main.go`, `openapi.json`, `e2e/drive/main.go`, README, CLAUDE.md; delete `internal/connect/page.html`.

**Interfaces — Produces:**
- `GET /library` → `{ revision, rows: LibraryRow[] }`, `LibraryRow = { path, brand, filament, filament_name, material, color, swatch, remaining, net_weight, finished, tag }` (one per spool, `path` = `brand/filament/spool`), read with `Client.Library` and kept 60 s; `409 spoolbook-connect/not-set-up` (title = the setup sentence) while `Setup()` is set; `502 spoolbook-connect/spoolbook` when the read fails.
- `GET /spools` rows gain `link_moved_to` when the library's `moved` maps the link's path.
- `GET /status` gains `library: { id, name }` once `Self` answered.
- `GET /token` and the guard stay (the session is a cookie; the bundle sends `?token=`).

- [ ] Tests for each of the above, and Review Focus 2, 3 and 5.
- [ ] Implement; `openapi.json` describes `/library` and the new fields (the manifest test parses it); e2e drive drops `/page` and reads `/library`.
- [ ] `go test ./...`; commit `feat(routes): serve the library to the page and drop the html page`.

### Task 5 (connect): the browser half builds and ships

**Files:** Create `client/` (generated by prusa-connect's `cmd/generate-client-sdk -module -document openapi.json -namespace com.github.aux.unstable-studios.spoolbook-connect -name spoolbook-connect-client -out ./client`), `ui/` (package.json, pnpm-workspace.yaml with overrides to `../.prusa-connect/packages/{typescript,svelte,standards}`, vite/svelte/vitest/eslint/tsconfig copied from prusa-connect `examples/spools/ui`, `src/index.ts`, `src/host.ts`, `src/styles.css`, `src/locales/en.json`), `scripts/ui-deps.sh` (shallow clone of prusa-connect at the tag into `.prusa-connect/`, build `packages/typescript` and `packages/svelte`); modify `module.yaml` (`ui` block per spec section 1, without `device_section`), `scripts/release.sh` (build `ui/` and copy `ui/dist/ui/index.js` and its assets into the release under `ui/`), `.github/workflows/ci.yml` (a `ui` job: ui-deps, `pnpm check`, `pnpm build`), `.gitignore` (`.prusa-connect/`, `ui/dist`, `node_modules`), README, CLAUDE.md (commands and layout).

- [ ] `index.ts` registers `page('spools')`, `settings('connection')`, `settings('matching')` with placeholder panes; manifest test passes against the SDK's parser.
- [ ] `sh scripts/ui-deps.sh && (cd ui && pnpm install && pnpm check && pnpm build)` passes; `sh scripts/release.sh` puts `ui/index.js` in the tarball and in `checksums.txt`.
- [ ] Commit `build(ui): add the browser half on connect's component library`.

### Task 6 (connect): Connection and Matching tabs

**Files:** Create `ui/src/connection/connection-pane.svelte` + test, `ui/src/matching/matching-pane.svelte` + test, `ui/src/api.ts` (binds the generated client: `status()`, `library()`, `spools()`, `link()`, `unlink()`), `ui/src/locales/en.json` keys.

- Connection: `SettingsPane` edged, like EasyPrint's. Rows: spoolbook address, library name (or ID), last refusal in words (`paused`), updates waiting (count), prints being followed (count); an `Alert` with `setup` when set, saying the token and library ID are entered in this module's Settings tab, and where to get them (spoolbook, Manage libraries, API tokens).
- Matching: the match order in four short lines (spec section 4), and that matching happens on the Spools page for now.
- [ ] Component tests with a fake api: setup alert shown/hidden; counts; refusal text.
- [ ] Commit `feat(ui): connection and matching tabs`.

### Task 7 (connect): Spools page

**Files:** Create `ui/src/spools/spools-page.svelte`, `spool-group.svelte`, `spool-picker.svelte`, `group.ts` (+ tests).

**Interfaces:** `groupRows(spools: SpoolRow[], library: LibraryRow[]): Group[]` in `group.ts`; `Group = { key, brand, material, color_rgba, rows }`, key = brand + material name + color; groups with an unlinked spool sort first.

- One table per page, grouped by filament and color (Materials' brand, material name, swatch). A row: Materials spool (#id, grams left, Archived badge), its spoolbook spool (filament, color, path, grams left in spoolbook) or a picker.
- Picker: a search select over `GET /library` rows not yet linked and not finished; rows whose brand and color hex are close to the Materials spool's are listed first; type to filter by brand, filament, color or path. Choosing links (`PUT /links/{id}?token=`); Unlink on linked rows.
- Errors in words from the route's `title`: not set up (with a link to the Connection tab), spoolbook unreachable (picker disabled, table still shown).
- [ ] Tests: grouping and order; picker ordering and filter; link and unlink call the api; Review Focus 1, 2, 4, 5.
- [ ] Commit `feat(ui): spools page with searchable linking`.

### Task 8: end to end and PR

- [ ] `sh e2e/run.sh` against Connect's demo with the release installed: the sidebar shows spoolbook, the Settings page shows Connection first, a link made from the page reaches the fake spoolbook. Screenshots at 1280 and 390 px, light and dark, attached to the PR.
- [ ] `unst:reviewer` and `unst:ux-reviewer` passes over the diff; fix or answer each finding.
- [ ] PR with base `feat/not-configured-state`: `Closes #39`, `Closes #40`, `Closes #41`, `Closes #42`; note the echo-core check (does a config-declared instance need `service.assets`).
