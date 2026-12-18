# Changelog

## [0.22.0](https://github.com/mad01/thismoon/compare/deps/v0.21.0...deps/v0.22.0) (2026-12-18)


### Features

* list the other MCP servers in the MCP registry ([#739](https://github.com/mad01/thismoon/issues/739)) ([e5f37b3](https://github.com/mad01/thismoon/commit/e5f37b3f2fd0e62c2d3f18e74a02bcc09faf5eff))

## [0.21.0](https://github.com/mad01/thismoon/compare/deps/v0.20.2...deps/v0.21.0) (2026-12-12)


### Features

* **events:** producers set a kind on their events ([#691](https://github.com/mad01/thismoon/issues/691)) ([43c3b42](https://github.com/mad01/thismoon/commit/43c3b42c469bf5aab64fab4406b957bc13e8c3a1))

## [0.20.2](https://github.com/mad01/thismoon/compare/deps/v0.20.1...deps/v0.20.2) (2026-12-11)


### Bug Fixes

* **deps:** bump zoekt, glob, the k8s client, esbuild and typescript ([#668](https://github.com/mad01/thismoon/issues/668)) ([8212734](https://github.com/mad01/thismoon/commit/82127340f2b75843e3f73e3f15b01bb4e6663ca4))
* **deps:** let the sandbox use the Go checksum database cache ([#670](https://github.com/mad01/thismoon/issues/670)) ([f146a22](https://github.com/mad01/thismoon/commit/f146a22dd246fcc0d390cd4b18ca78f52a6f35ef))

## [0.20.1](https://github.com/mad01/thismoon/compare/deps/v0.20.0...deps/v0.20.1) (2026-12-09)


### Bug Fixes

* finish in-flight work on shutdown in moondb, d-man and five services ([#633](https://github.com/mad01/thismoon/issues/633)) ([c426f2a](https://github.com/mad01/thismoon/commit/c426f2ab0103751332977edb7d8c201065db0e66))

## [0.20.0](https://github.com/mad01/thismoon/compare/deps/v0.19.0...deps/v0.20.0) (2026-11-13)


### Features

* **webkit:** date, clock and URL state helpers, DOM tests, narrow header ([#457](https://github.com/mad01/thismoon/issues/457)) ([c79d4b6](https://github.com/mad01/thismoon/commit/c79d4b68cb2fed5de6fa137a53c871e080b15af0))

## [0.19.0](https://github.com/mad01/thismoon/compare/deps/v0.18.2...deps/v0.19.0) (2026-11-13)


### Features

* **webkit:** shared relative time and duration format helpers ([#445](https://github.com/mad01/thismoon/issues/445)) ([e67364a](https://github.com/mad01/thismoon/commit/e67364ab3e201499055754ebea2f385b5cfc63bd))

## [0.18.2](https://github.com/mad01/thismoon/compare/deps/v0.18.1...deps/v0.18.2) (2026-11-13)


### Bug Fixes

* **deps:** keep keyboard focus after resolve, rescan and clear filter ([#441](https://github.com/mad01/thismoon/issues/441)) ([1510452](https://github.com/mad01/thismoon/commit/151045283cc3df9e74fa27ae3081969b8900e70f))

## [0.18.1](https://github.com/mad01/thismoon/compare/deps/v0.18.0...deps/v0.18.1) (2026-11-13)


### Bug Fixes

* **deps:** keep keyboard focus on filters and in the resolve dialog ([#440](https://github.com/mad01/thismoon/issues/440)) ([0dc1661](https://github.com/mad01/thismoon/commit/0dc16611c1c41d4b62f066e83e9762b726b6aa41))

## [0.18.0](https://github.com/mad01/thismoon/compare/deps/v0.17.0...deps/v0.18.0) (2026-11-13)


### Features

* **webkit:** look and keyboard pass across the kit and the service UIs ([#433](https://github.com/mad01/thismoon/issues/433)) ([bc9acbe](https://github.com/mad01/thismoon/commit/bc9acbec9bf4d4b7628c7e0b4d667ff2d215ad4e))

## [0.17.0](https://github.com/mad01/thismoon/compare/deps/v0.16.0...deps/v0.17.0) (2026-11-10)


### Features

* **deps:** check GitHub Actions refs against OSV by commit ([#321](https://github.com/mad01/thismoon/issues/321)) ([bdfa5f0](https://github.com/mad01/thismoon/commit/bdfa5f05cb6e937ac139d128189ea87a11a79926))
* **deps:** fail doctor when registry lookups go unanswered ([#324](https://github.com/mad01/thismoon/issues/324)) ([b60d1b3](https://github.com/mad01/thismoon/commit/b60d1b35e284f1370ae630e864099444bb54f4ce))
* **deps:** flag versions the registry withdrew or blocks ([#322](https://github.com/mad01/thismoon/issues/322)) ([6b3302a](https://github.com/mad01/thismoon/commit/6b3302aa7b9e8299522021eced09d3c13dc831cd))
* **deps:** map vendored JS files to npm and check them ([#318](https://github.com/mad01/thismoon/issues/318)) ([7bbb01b](https://github.com/mad01/thismoon/commit/7bbb01b28060b1765e84b147483fb5ba621620e5))
* **deps:** rank malicious findings first with their own alert ([#315](https://github.com/mad01/thismoon/issues/315)) ([eaedc9b](https://github.com/mad01/thismoon/commit/eaedc9bff10fe47270993f76deff4536f87145ba))
* **deps:** scan the installed mise npm and pipx trees ([#317](https://github.com/mad01/thismoon/issues/317)) ([c834cd3](https://github.com/mad01/thismoon/commit/c834cd37ef6d6df740bdb8b7076668e5c971994f))
* **sandbox:** render srt settings from access manifests beside the code ([#278](https://github.com/mad01/thismoon/issues/278)) ([04f6c54](https://github.com/mad01/thismoon/commit/04f6c54bc5cc3ff7cb534e1bbbe2f7474190f050))
* **sandbox:** run deps, status and speak-web under srt ([#280](https://github.com/mad01/thismoon/issues/280)) ([e6185e9](https://github.com/mad01/thismoon/commit/e6185e907a4271f6e370e93f320dd784d1e36c37))
* **sandbox:** run fleet processes under sandbox-runtime ([#274](https://github.com/mad01/thismoon/issues/274)) ([5bf57e9](https://github.com/mad01/thismoon/commit/5bf57e91707a8554b90d0ad9549661bceb12fd71))
* time spans for events since, next-move errors, status list ([736bb12](https://github.com/mad01/thismoon/commit/736bb12574dd8cfccb5d3dde225b2de58fe96527))


### Bug Fixes

* **deps:** match OSV Action advisories filed under a sub-path or URL ([#326](https://github.com/mad01/thismoon/issues/326)) ([89d126a](https://github.com/mad01/thismoon/commit/89d126a9f198af8c5295275543f53066378cb49b))

## [0.16.0](https://github.com/mad01/thismoon/compare/deps/v0.15.0...deps/v0.16.0) (2026-11-10)


### Features

* time spans for events since, next-move errors, status list ([736bb12](https://github.com/mad01/thismoon/commit/736bb12574dd8cfccb5d3dde225b2de58fe96527))

## [0.15.0](https://github.com/mad01/thismoon/compare/deps/v0.14.0...deps/v0.15.0) (2026-10-28)


### Features

* **deps:** fail doctor when registry lookups go unanswered ([#324](https://github.com/mad01/thismoon/issues/324)) ([b60d1b3](https://github.com/mad01/thismoon/commit/b60d1b35e284f1370ae630e864099444bb54f4ce))


### Bug Fixes

* **deps:** match OSV Action advisories filed under a sub-path or URL ([#326](https://github.com/mad01/thismoon/issues/326)) ([89d126a](https://github.com/mad01/thismoon/commit/89d126a9f198af8c5295275543f53066378cb49b))

## [0.14.0](https://github.com/mad01/thismoon/compare/deps/v0.13.0...deps/v0.14.0) (2026-10-28)


### Features

* **deps:** check GitHub Actions refs against OSV by commit ([#321](https://github.com/mad01/thismoon/issues/321)) ([bdfa5f0](https://github.com/mad01/thismoon/commit/bdfa5f05cb6e937ac139d128189ea87a11a79926))
* **deps:** flag versions the registry withdrew or blocks ([#322](https://github.com/mad01/thismoon/issues/322)) ([6b3302a](https://github.com/mad01/thismoon/commit/6b3302aa7b9e8299522021eced09d3c13dc831cd))
* **deps:** map vendored JS files to npm and check them ([#318](https://github.com/mad01/thismoon/issues/318)) ([7bbb01b](https://github.com/mad01/thismoon/commit/7bbb01b28060b1765e84b147483fb5ba621620e5))
* **deps:** rank malicious findings first with their own alert ([#315](https://github.com/mad01/thismoon/issues/315)) ([eaedc9b](https://github.com/mad01/thismoon/commit/eaedc9bff10fe47270993f76deff4536f87145ba))
* **deps:** scan the installed mise npm and pipx trees ([#317](https://github.com/mad01/thismoon/issues/317)) ([c834cd3](https://github.com/mad01/thismoon/commit/c834cd37ef6d6df740bdb8b7076668e5c971994f))

## [0.13.0](https://github.com/mad01/thismoon/compare/deps/v0.12.1...deps/v0.13.0) (2026-10-25)


### Features

* **sandbox:** render srt settings from access manifests beside the code ([#278](https://github.com/mad01/thismoon/issues/278)) ([04f6c54](https://github.com/mad01/thismoon/commit/04f6c54bc5cc3ff7cb534e1bbbe2f7474190f050))
* **sandbox:** run deps, status and speak-web under srt ([#280](https://github.com/mad01/thismoon/issues/280)) ([e6185e9](https://github.com/mad01/thismoon/commit/e6185e907a4271f6e370e93f320dd784d1e36c37))
* **sandbox:** run fleet processes under sandbox-runtime ([#274](https://github.com/mad01/thismoon/issues/274)) ([5bf57e9](https://github.com/mad01/thismoon/commit/5bf57e91707a8554b90d0ad9549661bceb12fd71))

## [0.12.1](https://github.com/mad01/thismoon/compare/deps/v0.12.0...deps/v0.12.1) (2026-10-21)


### Bug Fixes

* **deps:** scan Go under launchd and surface discovery errors ([#245](https://github.com/mad01/thismoon/issues/245)) ([cf2c18b](https://github.com/mad01/thismoon/commit/cf2c18bb9cf2b40a328d5b8cc97966c6a42c46ad))

## [0.12.0](https://github.com/mad01/thismoon/compare/deps/v0.11.0...deps/v0.12.0) (2026-10-13)


### Features

* report program status (OSC 7501) from the long-running commands ([#215](https://github.com/mad01/thismoon/issues/215)) ([8db8ae9](https://github.com/mad01/thismoon/commit/8db8ae9a8e576e714b77ac50f753a53a65d4e1d4))

## [0.11.0](https://github.com/mad01/thismoon/compare/deps/v0.10.0...deps/v0.11.0) (2026-10-02)


### Features

* **deps:** link the themes page from the shell ([d878e44](https://github.com/mad01/thismoon/commit/d878e447db10b54e47988c31de61d12576da4ecc))
* **services:** link the themes page from the deps, events, keeper-of-facts, speak and status shells ([1c8aac9](https://github.com/mad01/thismoon/commit/1c8aac9e8527bf379910401a798c02960d804451))

## [0.10.0](https://github.com/mad01/thismoon/compare/deps/v0.9.0...deps/v0.10.0) (2026-09-12)


### Features

* annotate MCP tools, gate csl semantic tools on config, bump go-sdk to v1.8.0-pre.2 ([82ec8c4](https://github.com/mad01/thismoon/commit/82ec8c4898885b97945f2dc08edcf6584040814c))
* **deps:** annotate MCP tools with read-only and open-world hints ([d0b9f9a](https://github.com/mad01/thismoon/commit/d0b9f9ae2bc26f72623785e2fa809f7bb9eb0643))

## [0.9.0](https://github.com/mad01/thismoon/compare/deps/v0.8.0...deps/v0.9.0) (2026-08-29)


### Features

* **deps:** compiled exclude globs, loud pattern errors, deps_doctor tool ([205a0c5](https://github.com/mad01/thismoon/commit/205a0c58d766b1727a7810fff6cb9a5ecf14d6eb))
* **kit:** confdir, envdefault, notify, and doctor-report packages ([f5fb0dc](https://github.com/mad01/thismoon/commit/f5fb0dc966f4b12f1ab0f7e044d2281cbcfbb1e9))

## [0.8.0](https://github.com/mad01/thismoon/compare/deps/v0.7.1...deps/v0.8.0) (2026-08-24)


### Features

* agent-facing operating docs across all components (ADR-0009) ([#172](https://github.com/mad01/thismoon/issues/172)) ([03b3db8](https://github.com/mad01/thismoon/commit/03b3db8887a744910ee4772309cf88a9fcf0ced6))
* **deps:** add config command ([9a7b0b7](https://github.com/mad01/thismoon/commit/9a7b0b797713526c07e60c2f3c376a632183b170))
* **deps:** discover PyPI deps from requirements.txt ([#61](https://github.com/mad01/thismoon/issues/61)) ([3dd8acd](https://github.com/mad01/thismoon/commit/3dd8acdcf3903d2e3c01460fa0926b7c30c4486f))
* **deps:** discover Swift packages from Package.resolved ([#63](https://github.com/mad01/thismoon/issues/63)) ([c4b8942](https://github.com/mad01/thismoon/commit/c4b89426e2fbab169b4f339a56e10d244e37c544))
* **deps:** import deps service from dotfiles as services/deps ([5104a1b](https://github.com/mad01/thismoon/commit/5104a1b290bc1175d3a818aca98dd1f3401e7d61))
* doctor contract for serve-bearing components (ADR-0009 wave 2) ([#174](https://github.com/mad01/thismoon/issues/174)) ([1ed2b87](https://github.com/mad01/thismoon/commit/1ed2b87a4c6a97d63382d03b182f0362ed6fc9f1))
* in-band hints on zero-result MCP tool responses ([#176](https://github.com/mad01/thismoon/issues/176)) ([2747c1e](https://github.com/mad01/thismoon/commit/2747c1ee2dfcd17b9c68cba63c96e8e4cb8be27a))
* migrate present, status, pr, deps, events from dotfiles ([6da5bc2](https://github.com/mad01/thismoon/commit/6da5bc2e982e14e31aa76eaf0e71bcf1249ba270))
* shared buildinfo package — commit/tag/build time in version and /version across all components ([#125](https://github.com/mad01/thismoon/issues/125)) ([6b2ee8b](https://github.com/mad01/thismoon/commit/6b2ee8b29f7ff1180e7f69cc8a3cbe58a8cefe38))


### Bug Fixes

* ship MCP field descriptions via the jsonschema tag ([#178](https://github.com/mad01/thismoon/issues/178)) ([d83cfd4](https://github.com/mad01/thismoon/commit/d83cfd4e05f10c4f406f010ce0d01c18fff4afe6))

## [0.7.1](https://github.com/mad01/thismoon/compare/deps/v0.7.0...deps/v0.7.1) (2026-08-22)


### Bug Fixes

* ship MCP field descriptions via the jsonschema tag ([#178](https://github.com/mad01/thismoon/issues/178)) ([c38161e](https://github.com/mad01/thismoon/commit/c38161ed0ecb106ae64b3b9bf02a9039c7879a21))

## [0.7.0](https://github.com/mad01/thismoon/compare/deps/v0.6.0...deps/v0.7.0) (2026-08-22)


### Features

* in-band hints on zero-result MCP tool responses ([#176](https://github.com/mad01/thismoon/issues/176)) ([f48f1b0](https://github.com/mad01/thismoon/commit/f48f1b0c9f278f081a457555f8f7716bfc229f4f))

## [0.6.0](https://github.com/mad01/thismoon/compare/deps/v0.5.0...deps/v0.6.0) (2026-08-22)


### Features

* doctor contract for serve-bearing components (ADR-0009 wave 2) ([#174](https://github.com/mad01/thismoon/issues/174)) ([1e68bf4](https://github.com/mad01/thismoon/commit/1e68bf47c522c671828c2cd05fa5ea5ef20e0d87))

## [0.5.0](https://github.com/mad01/thismoon/compare/deps/v0.4.0...deps/v0.5.0) (2026-08-22)


### Features

* agent-facing operating docs across all components (ADR-0009) ([#172](https://github.com/mad01/thismoon/issues/172)) ([d52b48a](https://github.com/mad01/thismoon/commit/d52b48a5983e3c3f3ed8d1d1f30d269c326f5bee))

## [0.4.0](https://github.com/mad01/thismoon/compare/deps/v0.3.0...deps/v0.4.0) (2026-08-13)


### Features

* **deps:** add config command ([252ebca](https://github.com/mad01/thismoon/commit/252ebcacb83041a2f05a5f04d64a137305787443))
* shared buildinfo package — commit/tag/build time in version and /version across all components ([#125](https://github.com/mad01/thismoon/issues/125)) ([3fc9af5](https://github.com/mad01/thismoon/commit/3fc9af5f3014052300da6ab55325190623867d96))

## [0.3.0](https://github.com/mad01/thismoon/compare/deps/v0.2.0...deps/v0.3.0) (2026-07-12)


### Features

* **deps:** discover Swift packages from Package.resolved ([#63](https://github.com/mad01/thismoon/issues/63)) ([7bd1db0](https://github.com/mad01/thismoon/commit/7bd1db0e1bb435d06fa86403e7c1262c51fef7d4))

## [0.2.0](https://github.com/mad01/thismoon/compare/deps/v0.1.0...deps/v0.2.0) (2026-07-12)


### Features

* **deps:** discover PyPI deps from requirements.txt ([#61](https://github.com/mad01/thismoon/issues/61)) ([57ed27a](https://github.com/mad01/thismoon/commit/57ed27ac66b56a2852630627530406b377312823))

## 0.1.0 (2026-07-06)


### Features

* **deps:** import deps service from dotfiles as services/deps ([c23103a](https://github.com/mad01/thismoon/commit/c23103aaca526afb465b2b5da6c8bdde394c4984))
* migrate present, status, pr, deps, events from dotfiles ([29163ed](https://github.com/mad01/thismoon/commit/29163ed52a19d03cbc384c0e0187efa6724da1dd))
