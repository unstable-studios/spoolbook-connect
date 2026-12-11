# Upstream ask: Materials writes in its contract, and module status

Draft for prusa3d/prusa-connect (issue #49). **Not filed:** it waits on
Mike's OK. Written against Connect `v0.1.0-beta.3`; the module builds on SDK `v0.1.0-beta.2`.

---

**Title:** Materials: name the spool writes in the public contract, and let a
module report a status condition

### What we're building

spoolbook-connect is a Connect Local module that keeps a Spoolbook library
(a filament inventory) in step with Materials. From 0.4 it gives every spool
a twin on the other side: it adds a Materials spool for each Spoolbook spool,
and when a printer reads an OpenPrintTag tag and Materials adds that spool,
it folds the hand-made twin into the tagged one. It also archives a spool
used up in Spoolbook.

### 1. The writes it uses are not in Materials' contract

The README's "For other extensions" section names four reads and two
events as the public contract. The module also calls, through `routes.call`
as itself:

| route | what for |
| --- | --- |
| `POST /spools` | add the Materials twin of a Spoolbook spool (quantity 1) |
| `PATCH /spools/{id}` | archive a used-up spool (`archived`, `archive_reason: consumed`), move a location |
| `POST /custom-materials` | a material for a spool whose color has no OpenPrintTag material |
| `POST /spools/{id}/merge` | fold a hand-made spool into the one a printer's tag reported |

They work today: a call with no principal runs as the module,
`sink:<instance>` (`internal/app/resourcehost/calls.go`). But nothing says
they stay, so a minor release could break the module.

**Ask:** list these writes, with their refusal codes (`materials/NOT_FOUND`,
`materials/MERGE_REFUSED`, `materials/SPOOL_ASSIGNED`,
`materials/SPOOL_ARCHIVED`), in the contract table, or say which of
them other extensions shouldn't rely on. A narrower alternative that would
also do: a documented "merge or replace" for the case above, since that is
the write most tied to Materials' own model.

Two smaller questions on the same writes:

- A custom material is visible only to its owner, while spools copy its
  fields. Is a module owning the custom materials it creates the intended
  pattern, or should those be shared with the operator?
- `GET /materials/{uuid}` is in the contract, and the module reads a
  package's GTIN from it to match a boxed spool by barcode. Are the
  package and GTIN fields part of that contract, or free to change?
- `POST /spools` has no idempotency key. The module marks each spool it adds
  with a first notes line (`spoolbook: <path>`) to find it again after a
  lost answer. An `Idempotency-Key` header, or a client-set `external_id`,
  would make that unnecessary.

### 2. A module can't say it needs attention

When the module isn't paired, or Spoolbook refuses its token, the only place
that says so is the module's own Connection tab and `GET /status`. The
Extensions page shows it as running and healthy.

**Ask:** a way for a running module to report a condition the host shows on
the Extensions page: a level (ok, attention, error) and one short sentence,
cleared by the module. For example a `plugin.status` notification, or a
field the module's `routes.serve` answers on a well-known path.

### Links

- Module: https://github.com/unstable-studios/spoolbook-connect
- Design: `docs/superpowers/specs/2026-12-10-native-extension-design.md`,
  section "Phases"
