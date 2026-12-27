# Changelog

## [0.3.9](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.8...v0.3.9) (2026-12-25)


### Features

* **bridgekit:** send the time an amount was set or a print finished ([#88](https://github.com/unstable-studios/spoolbook-connect/issues/88)) ([90a6f0c](https://github.com/unstable-studios/spoolbook-connect/commit/90a6f0cb29a36eacf15c218c8e8a15993a84b227))


### Bug Fixes

* **bridgekit:** date an update sent without a time by its print too ([#92](https://github.com/unstable-studios/spoolbook-connect/issues/92)) ([7cebbf4](https://github.com/unstable-studios/spoolbook-connect/commit/7cebbf4218bfb3b3b0469850643b724beff76146))
* keep a print when Connect, Materials or the store doesn't answer ([#93](https://github.com/unstable-studios/spoolbook-connect/issues/93)) ([11a3c13](https://github.com/unstable-studios/spoolbook-connect/commit/11a3c1395167d6a8c039c1216cf01e1fa4003635))

## [0.3.8](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.7...v0.3.8) (2026-12-24)


### Miscellaneous

* **deps:** let Renovate update the ui lockfile, hold Connect's pins ([#84](https://github.com/unstable-studios/spoolbook-connect/issues/84)) ([113a7a7](https://github.com/unstable-studios/spoolbook-connect/commit/113a7a756700999b483aa57c17ebf3f6941ec47e))
* **deps:** update npm (patch/minor) — all together ([#79](https://github.com/unstable-studios/spoolbook-connect/issues/79)) ([aea282b](https://github.com/unstable-studios/spoolbook-connect/commit/aea282b17612cc43a198db787fd9e2c2eea4fbc6))

## [0.3.7](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.6...v0.3.7) (2026-12-23)


### Bug Fixes

* **setup:** tell an update-only token what to fix ([#81](https://github.com/unstable-studios/spoolbook-connect/issues/81)) ([ec8e997](https://github.com/unstable-studios/spoolbook-connect/commit/ec8e997f9a41aca0276221f7ff616174ae24a0b6))


### Miscellaneous

* **deps:** update go module directive to v1.27.5 ([#78](https://github.com/unstable-studios/spoolbook-connect/issues/78)) ([dda7121](https://github.com/unstable-studios/spoolbook-connect/commit/dda71216a7a51a84630c3dbe3faa664c4b07d332))

## [0.3.6](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.5...v0.3.6) (2026-12-11)


### Features

* **ui:** create in spoolbook, clean headings and columns, gradient swatches ([#74](https://github.com/unstable-studios/spoolbook-connect/issues/74)) ([d190a55](https://github.com/unstable-studios/spoolbook-connect/commit/d190a55a03ac254ffcb12a8e3be741dc2710b753))

## [0.3.5](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.4...v0.3.5) (2026-12-11)


### Bug Fixes

* **ui:** keep the printer section steady, and show only tools in use ([#72](https://github.com/unstable-studios/spoolbook-connect/issues/72)) ([3d8a4c3](https://github.com/unstable-studios/spoolbook-connect/commit/3d8a4c3f0646c3e3fab40ad9e58a6bbdb673d1b9))

## [0.3.4](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.3...v0.3.4) (2026-12-11)


### Bug Fixes

* **ui:** send JSON on every guarded write, and explain first sync ([#70](https://github.com/unstable-studios/spoolbook-connect/issues/70)) ([83bebf4](https://github.com/unstable-studios/spoolbook-connect/commit/83bebf4364eaf353c4790b9360fd91980d496d2d))

## [0.3.3](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.2...v0.3.3) (2026-12-11)


### Features

* **ui:** add a dashboard card of grams left by material ([#66](https://github.com/unstable-studios/spoolbook-connect/issues/66)) ([84a412d](https://github.com/unstable-studios/spoolbook-connect/commit/84a412d3dcfcd73727c0097ac57174a798023870))
* **ui:** show each tool's spoolbook spool on the printer's status tab ([#65](https://github.com/unstable-studios/spoolbook-connect/issues/65)) ([f51e28c](https://github.com/unstable-studios/spoolbook-connect/commit/f51e28cca719f5b8cb869c11798240a744b65e55))


### Bug Fixes

* write Spoolbook as a name, and give its page a book icon ([#68](https://github.com/unstable-studios/spoolbook-connect/issues/68)) ([637e537](https://github.com/unstable-studios/spoolbook-connect/commit/637e53756c46dc2372ba14860397b4bbea77456d))


### Documentation

* say what a rollback to 0.2.x drops ([#64](https://github.com/unstable-studios/spoolbook-connect/issues/64)) ([e492500](https://github.com/unstable-studios/spoolbook-connect/commit/e492500c924f681a23d1e789a3b8478643f41d03))

## [0.3.2](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.1...v0.3.2) (2026-12-11)


### Features

* **match:** decide a materials spool's spoolbook color and twin ([#54](https://github.com/unstable-studios/spoolbook-connect/issues/54)) ([a764cf9](https://github.com/unstable-studios/spoolbook-connect/commit/a764cf9b07454c5b6e027ff9c6be8aca0f0bc0a2))
* **pairing:** pair with a spoolbook library by code, and disconnect ([#59](https://github.com/unstable-studios/spoolbook-connect/issues/59)) ([242a62c](https://github.com/unstable-studios/spoolbook-connect/commit/242a62c771e023dd3be6c20257c6aff2ccd08ddd))
* **review:** review and apply the first sync on the spools page ([#58](https://github.com/unstable-studios/spoolbook-connect/issues/58)) ([82786b1](https://github.com/unstable-studios/spoolbook-connect/commit/82786b16b20bfd06f6de22ed1303b8a846ea8b59))
* **twins:** carry used up and archived to the twin, once ([#57](https://github.com/unstable-studios/spoolbook-connect/issues/57)) ([df72b19](https://github.com/unstable-studios/spoolbook-connect/commit/df72b19e896bebe57ae7ff8dd4a712c873e6357d))
* **twins:** give materials spools a spoolbook twin and merge tag spools ([#56](https://github.com/unstable-studios/spoolbook-connect/issues/56)) ([eb924ce](https://github.com/unstable-studios/spoolbook-connect/commit/eb924ce27730ed1ea67ba38759f3ed6416373191))
* **twins:** give spoolbook spools a materials twin ([#55](https://github.com/unstable-studios/spoolbook-connect/issues/55)) ([033ec48](https://github.com/unstable-studios/spoolbook-connect/commit/033ec485a12cf618853e24650d5182e2426f8767))


### Documentation

* **upstream:** draft the materials writes and module status ask ([#60](https://github.com/unstable-studios/spoolbook-connect/issues/60)) ([f56142a](https://github.com/unstable-studios/spoolbook-connect/commit/f56142adab3d0a8257e6d67e8e41d00e92a65fd7))

## [0.3.1](https://github.com/unstable-studios/spoolbook-connect/compare/v0.3.0...v0.3.1) (2026-12-11)


### Features

* start without a token and say what to set up ([#37](https://github.com/unstable-studios/spoolbook-connect/issues/37)) ([723bc22](https://github.com/unstable-studios/spoolbook-connect/commit/723bc2274e791833aa38f5f13c5b0f5245fb0df8))
* **ui:** native spools page and connection tab ([#53](https://github.com/unstable-studios/spoolbook-connect/issues/53)) ([61a3788](https://github.com/unstable-studios/spoolbook-connect/commit/61a378895752e92c04d9d6a6b1ba56cd44fb74a6))


### Documentation

* design spoolbook-connect as a native connect extension ([#38](https://github.com/unstable-studios/spoolbook-connect/issues/38)) ([c676255](https://github.com/unstable-studios/spoolbook-connect/commit/c6762550bf9e6bfb720c6e75c07051c3d79804bd))

## [0.3.0](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.6...v0.3.0) (2026-12-10)


### ⚠ BREAKING CHANGES

* **bridgekit:** GET /links answers outside_spool where it answered materials_spool.
* **links:** the /links PUT body takes brand, not vendor.

### Features

* **bridgekit:** name a link's outside spool generically ([#33](https://github.com/unstable-studios/spoolbook-connect/issues/33)) ([3c1b3a1](https://github.com/unstable-studios/spoolbook-connect/commit/3c1b3a188112a3b3f9da97e504beca03a496b624))
* **links:** say brand, not vendor, for a spool's filament ([#32](https://github.com/unstable-studios/spoolbook-connect/issues/32)) ([4589fd6](https://github.com/unstable-studios/spoolbook-connect/commit/4589fd62befbc8b8ff177360c776c1996249bae3))

## [0.2.6](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.5...v0.2.6) (2026-12-08)


### CI/CD

* add an always-run ci-gate check ([#29](https://github.com/unstable-studios/spoolbook-connect/issues/29)) ([0d8745f](https://github.com/unstable-studios/spoolbook-connect/commit/0d8745f9e3cc398f7eac2a020d8e396251bfdf5c))

## [0.2.5](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.4...v0.2.5) (2026-12-07)


### Features

* **bridge:** send loaded and unloaded events for spools on a tool ([#28](https://github.com/unstable-studios/spoolbook-connect/issues/28)) ([34a647f](https://github.com/unstable-studios/spoolbook-connect/commit/34a647fa200695b6be50e94eacc1fa64a155d96f))


### Code Refactoring

* **pkg:** move the spoolbook client, links and outbox into a shared package ([#25](https://github.com/unstable-studios/spoolbook-connect/issues/25)) ([474f92b](https://github.com/unstable-studios/spoolbook-connect/commit/474f92bf990527f0b7396d0eb7560b7ce7adab3b))


### Miscellaneous

* **deps:** update go module directive to v1.27.4 ([#22](https://github.com/unstable-studios/spoolbook-connect/issues/22)) ([fe569ee](https://github.com/unstable-studios/spoolbook-connect/commit/fe569eedf9cece8a2ccc534dfad512791c5c925e))

## [0.2.4](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.3...v0.2.4) (2026-11-29)


### CI/CD

* **release:** stop passing require-app ([#19](https://github.com/unstable-studios/spoolbook-connect/issues/19)) ([f073dc5](https://github.com/unstable-studios/spoolbook-connect/commit/f073dc5be875bad54029d410c56a1e3e0b0803ae))

## [0.2.3](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.2...v0.2.3) (2026-11-29)


### CI/CD

* **release:** mint the release token from the release app ([#17](https://github.com/unstable-studios/spoolbook-connect/issues/17)) ([7b39ca7](https://github.com/unstable-studios/spoolbook-connect/commit/7b39ca74b74ac459cf5b2a55420bc2f6b92a103f))

## [0.2.2](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.1...v0.2.2) (2026-11-28)


### Bug Fixes

* **deps:** update module github.com/prusa3d/prusa-connect/sdk to v0.1.0-beta.2 ([#11](https://github.com/unstable-studios/spoolbook-connect/issues/11)) ([46a7abf](https://github.com/unstable-studios/spoolbook-connect/commit/46a7abf9abd34c0ea22e96dd64b70a52c481be6c))


### Documentation

* update sdk and e2e references to beta.2 ([#16](https://github.com/unstable-studios/spoolbook-connect/issues/16)) ([7fb9afe](https://github.com/unstable-studios/spoolbook-connect/commit/7fb9afef23408c797cf91c98a354d40e748091a4))


### Miscellaneous

* **deps:** use the org renovate preset ([#12](https://github.com/unstable-studios/spoolbook-connect/issues/12)) ([8e91745](https://github.com/unstable-studios/spoolbook-connect/commit/8e917458f53eec086579638869a92118d9ac549d))

## [0.2.1](https://github.com/unstable-studios/spoolbook-connect/compare/v0.2.0...v0.2.1) (2026-11-22)


### Documentation

* point the setup at spoolbook's API tokens card ([#10](https://github.com/unstable-studios/spoolbook-connect/issues/10)) ([33f529e](https://github.com/unstable-studios/spoolbook-connect/commit/33f529ec9f4de7f80b34c707682571d644273dd0))


### Miscellaneous

* configure Renovate ([3e9e9a7](https://github.com/unstable-studios/spoolbook-connect/commit/3e9e9a7efa15c8457882fe3663ff85362fc5aa4a))
* **deps:** update actions/checkout action to v7 ([#7](https://github.com/unstable-studios/spoolbook-connect/issues/7)) ([452ad1a](https://github.com/unstable-studios/spoolbook-connect/commit/452ad1a578a7ab1d5a912692485d5d9beeb63ed9))
* **deps:** update actions/setup-go action to v7 ([#8](https://github.com/unstable-studios/spoolbook-connect/issues/8)) ([1d68fd1](https://github.com/unstable-studios/spoolbook-connect/commit/1d68fd1bf38066dba8b84f1001d63fdf05703166))

## [0.2.0](https://github.com/unstable-studios/spoolbook-connect/compare/v0.1.1...v0.2.0) (2026-11-20)


### ⚠ BREAKING CHANGES

* from this release the license is OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1 instead of MIT. Versions 0.1.1 and earlier stay MIT.

### Miscellaneous

* license under OCL v1.1, as Prusa Connect is ([#4](https://github.com/unstable-studios/spoolbook-connect/issues/4)) ([9bf076f](https://github.com/unstable-studios/spoolbook-connect/commit/9bf076f2d2d76185e4380d4a27eb6e82c2359b2d))

## [0.1.1](https://github.com/unstable-studios/spoolbook-connect/compare/v0.1.0...v0.1.1) (2026-11-20)


### Features

* spoolbook bridge module for Prusa Connect Local ([#1](https://github.com/unstable-studios/spoolbook-connect/issues/1)) ([dc37a6f](https://github.com/unstable-studios/spoolbook-connect/commit/dc37a6fd5ac28822cdc5ebe81b1a9efad2e359b9))
