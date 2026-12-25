# CLAUDE.md

spoolbook-connect: a Prusa Connect Local module (Go) that keeps Spoolbook's
spools in step with Connect's Materials extension. Design:
`unstable-studios/spoolbook` `docs/spikes/prusa-connect-local.md`, issue
unstable-studios/spoolbook#239.

## Commands

Go isn't installed on the maintainer's host; use podman:

```bash
podman run --rm --pull=newer -v "$PWD":/src:Z -v gomod:/go/pkg/mod -w /src docker.io/library/golang:1.27 go test ./...
sh scripts/release.sh            # release/ and the .tar.gz Connect installs (inside the container)
sh e2e/run.sh                    # end to end against Connect's demo; see the header for the podman line
sh scripts/ui-deps.sh            # once: Connect's @prusa packages, built from a checkout (not on npm)
sh scripts/ui-build.sh check     # the browser half: lint, format, types, tests, bundle
```

## Layout

- `main.go`: SDK glue only (handshake, `plugin.configure`, the event stream,
  routes). Keep logic out of it.
- `internal/bridge`: Connect's events to Spoolbook updates, and settling a
  print's grams (that logic stays here, not shared). No SDK imports; tested
  with `bridgekit.MemKV` and fakes.
- `internal/connect`: the SDK adapters (record store, Materials'
  `routes.call`, the event dispatcher, this module's routes, and the
  library read for the Spools page).
- `internal/match`: which Spoolbook color a Materials spool is (tag, OPT
  material, OPT package, GTIN, then brand, type and one near color), and
  which spool is its twin (closest amount left). Never guesses; no SDK imports.
- `internal/twins`: the plan (every spool on one side gets a twin on the
  other, grouped by color) and the runner that makes it, through the
  `Materials` adapter (`internal/connect/materials_write.go`: Materials'
  writes aren't its public contract, so they all go through there). Nothing is
  made in the background until the first plan is applied (Apply on the
  Spools page); Review later only hides the review. A
  Materials create carries `spoolbook: <path>` as its first notes line, so a
  lost answer is found, not made twice. No SDK imports.
- `internal/pairing`: pairing with a library by code (Spoolbook's device
  pairing), keeping the token in the store, and disconnecting (revoking the
  token, retried). Options win when set. No SDK imports.
- `internal/setup`: the settings to a client, or a sentence saying what to
  fix; and the token check with Spoolbook. No SDK imports.
- `pkg/bridgekit`: the parts any bridge shares: store interface (`KV`,
  `MemKV`), links, the outbox, `PrintID`, and `Migrate`, which rewrites records
  an older release stored (run on every start, before anything reads them; a
  rename of a stored key adds its old name to `linkRenames` or
  `spoolRenames`). An amount or a print is queued with the time it happened
  (`at`, `print.at`), never the time it is sent. One queued by 0.3.8 or older
  has none and goes without; `untimed/` keeps when that arrived, and an older
  amount for the spool is sent as of then. A new spool is sent as of the stock
  read its amount is from (`internal/twins`). No SDK imports.
- `pkg/spoolbook`: the token API client. No SDK imports.
- `ui/`: the browser half, Svelte 5 on Connect's `@prusa/connect-ui` (Spools
  page, Connection tab, printer section, dashboard card), registered in `ui/src/index.ts` and
  declared under `ui.contributes` in `module.yaml`. `client/` is generated
  from `openapi.json` (`generate-client-sdk -module`); regenerate it when a
  route changes. UI text goes through `host.t` and `ui/src/locales/en.json`.
  `@prusa/frontend-standards` alone comes from GitHub, at the commit
  `scripts/ui-deps.sh` pins, so the lockfile updates without the checkout.
- `module.yaml`, `openapi.json`: checked by tests with the SDK's own parsers.
  `Settings` in `main.go` must match `options` (strict decoding).

## Conventions

- Feature branches and PRs; `main` is protected. Conventional commits
  (`feat(bridge): ...`), lowercase, imperative, no trailing period.
  release-please bumps `module.yaml` and `main.go` (`x-release-please-version`).
- `gofmt`, `go vet` and `go test` must pass (CI runs all three).
- Never log or return the token in an error.
- The SDK is `github.com/prusa3d/prusa-connect/sdk` at its `sdk/v*` tag.
  Materials' routes and events are its public contract (its README, "For
  other extensions"); read field names from its `openapi.json`, don't guess.
- US English in code, docs and UI text; UI text says what to do, briefly.
