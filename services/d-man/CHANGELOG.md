# Changelog

## [0.10.3](https://github.com/mad01/thismoon/compare/d-man/v0.10.2...d-man/v0.10.3) (2026-12-18)


### Bug Fixes

* **d-man:** serve only the folder owner's own games from games_dir ([#731](https://github.com/mad01/thismoon/issues/731)) ([22cf2d9](https://github.com/mad01/thismoon/commit/22cf2d97a8491ded4f7f7165cffc85efa3b1d485))

## [0.10.2](https://github.com/mad01/thismoon/compare/d-man/v0.10.1...d-man/v0.10.2) (2026-12-18)


### Bug Fixes

* **d-man:** as root, read and create in the config folder only where its owner controls the path ([#723](https://github.com/mad01/thismoon/issues/723)) ([623222f](https://github.com/mad01/thismoon/commit/623222f5f87a31aecc12981ab179bbdd5ef18c4d))

## [0.10.1](https://github.com/mad01/thismoon/compare/d-man/v0.10.0...d-man/v0.10.1) (2026-12-18)


### Bug Fixes

* **d-man:** write root-side state through a directory handle ([#709](https://github.com/mad01/thismoon/issues/709)) ([903ff01](https://github.com/mad01/thismoon/commit/903ff01e302f53f4422ee118d16f4b48fa48fee0))

## [0.10.0](https://github.com/mad01/thismoon/compare/d-man/v0.9.5...d-man/v0.10.0) (2026-12-12)


### Features

* **events:** producers set a kind on their events ([#691](https://github.com/mad01/thismoon/issues/691)) ([43c3b42](https://github.com/mad01/thismoon/commit/43c3b42c469bf5aab64fab4406b957bc13e8c3a1))

## [0.9.5](https://github.com/mad01/thismoon/compare/d-man/v0.9.4...d-man/v0.9.5) (2026-12-09)


### Bug Fixes

* finish in-flight work on shutdown in moondb, d-man and five services ([#633](https://github.com/mad01/thismoon/issues/633)) ([c426f2a](https://github.com/mad01/thismoon/commit/c426f2ab0103751332977edb7d8c201065db0e66))

## [0.9.4](https://github.com/mad01/thismoon/compare/d-man/v0.9.3...d-man/v0.9.4) (2026-12-09)


### Bug Fixes

* **moondb,d-man:** wait for in-flight requests before serve returns ([#626](https://github.com/mad01/thismoon/issues/626)) ([1ad2c89](https://github.com/mad01/thismoon/commit/1ad2c89ba459399278a6fd45077e66655453c970))

## [0.9.3](https://github.com/mad01/thismoon/compare/d-man/v0.9.2...d-man/v0.9.3) (2026-12-06)


### Bug Fixes

* **d-man:** leave the hosts file alone when a reload fails ([#608](https://github.com/mad01/thismoon/issues/608)) ([0fadad9](https://github.com/mad01/thismoon/commit/0fadad9b2fabcf95cd49cb8bf46811181be158b1))

## [0.9.2](https://github.com/mad01/thismoon/compare/d-man/v0.9.1...d-man/v0.9.2) (2026-11-13)


### Bug Fixes

* **d-man:** make a certificate only for a configured host ([#477](https://github.com/mad01/thismoon/issues/477)) ([c84138c](https://github.com/mad01/thismoon/commit/c84138c382c15fef8d5b5b3730bc1c6fb53af65d))
* **d-man:** run block page games at a fixed 60 steps a second ([#478](https://github.com/mad01/thismoon/issues/478)) ([7a66f23](https://github.com/mad01/thismoon/commit/7a66f23f284438ded8b69d4ba6223fe2ce3dbd82))

## [0.9.1](https://github.com/mad01/thismoon/compare/d-man/v0.9.0...d-man/v0.9.1) (2026-11-13)


### Bug Fixes

* **d-man:** answer sites.json only on a configured host ([#469](https://github.com/mad01/thismoon/issues/469)) ([26d4979](https://github.com/mad01/thismoon/commit/26d497953d89289d8a49eeb8a7c81bcc3ff0dc95))

## [0.9.0](https://github.com/mad01/thismoon/compare/d-man/v0.8.0...d-man/v0.9.0) (2026-11-13)


### Features

* **d-man:** same-origin settings endpoint for the web kit ([#455](https://github.com/mad01/thismoon/issues/455)) ([4dd24de](https://github.com/mad01/thismoon/commit/4dd24dedfec8543aee6e767e9c66be40d08c7e40))

## [0.8.0](https://github.com/mad01/thismoon/compare/d-man/v0.7.0...d-man/v0.8.0) (2026-10-25)


### Features

* **sandbox:** render srt settings from access manifests beside the code ([#278](https://github.com/mad01/thismoon/issues/278)) ([04f6c54](https://github.com/mad01/thismoon/commit/04f6c54bc5cc3ff7cb534e1bbbe2f7474190f050))

## [0.7.0](https://github.com/mad01/thismoon/compare/d-man/v0.6.1...d-man/v0.7.0) (2026-10-21)


### Features

* **d-man:** add a profile subcommand that switches the block list ([#259](https://github.com/mad01/thismoon/issues/259)) ([03f6557](https://github.com/mad01/thismoon/commit/03f6557174bb4785ce1da644d6f7f194e4701740))

## [0.6.1](https://github.com/mad01/thismoon/compare/d-man/v0.6.0...d-man/v0.6.1) (2026-08-29)


### Bug Fixes

* **d-man:** CORS allowlist, XDG-aware config cascade ([ec57f31](https://github.com/mad01/thismoon/commit/ec57f31f5e21382a499c39aa0d6225e35faf4f96))

## [0.6.0](https://github.com/mad01/thismoon/compare/d-man/v0.5.0...d-man/v0.6.0) (2026-08-22)


### Features

* doctor contract for serve-bearing components (ADR-0009 wave 2) ([#174](https://github.com/mad01/thismoon/issues/174)) ([1e68bf4](https://github.com/mad01/thismoon/commit/1e68bf47c522c671828c2cd05fa5ea5ef20e0d87))

## [0.5.0](https://github.com/mad01/thismoon/compare/d-man/v0.4.0...d-man/v0.5.0) (2026-08-22)


### Features

* agent-facing operating docs across all components (ADR-0009) ([#172](https://github.com/mad01/thismoon/issues/172)) ([d52b48a](https://github.com/mad01/thismoon/commit/d52b48a5983e3c3f3ed8d1d1f30d269c326f5bee))

## [0.4.0](https://github.com/mad01/thismoon/compare/d-man/v0.3.1...d-man/v0.4.0) (2026-08-13)


### Features

* **d-man:** add config command ([d4678c0](https://github.com/mad01/thismoon/commit/d4678c0e11a27c16939a097f088b4143885fe8d3))
* shared buildinfo package — commit/tag/build time in version and /version across all components ([#125](https://github.com/mad01/thismoon/issues/125)) ([3fc9af5](https://github.com/mad01/thismoon/commit/3fc9af5f3014052300da6ab55325190623867d96))

## [0.3.1](https://github.com/mad01/thismoon/compare/d-man/v0.3.0...d-man/v0.3.1) (2026-07-15)


### Bug Fixes

* **d-man:** fall back to /etc/d-man/routes.toml when the user config is absent ([#91](https://github.com/mad01/thismoon/issues/91)) ([8854b1c](https://github.com/mad01/thismoon/commit/8854b1c74e27b4e11f344b17f8f4c7b4af6792f4))

## [0.3.0](https://github.com/mad01/thismoon/compare/d-man/v0.2.0...d-man/v0.3.0) (2026-07-10)


### Features

* **d-man:** plugin retro arcade on the block page ([#38](https://github.com/mad01/thismoon/issues/38)) ([15318c6](https://github.com/mad01/thismoon/commit/15318c604638f5b0340745b4cf5c76b3e28106fe))

## [0.2.0](https://github.com/mad01/thismoon/compare/d-man/v0.1.0...d-man/v0.2.0) (2026-07-08)


### Features

* **d-man:** config-based DNS block list with local block-page minigame ([#34](https://github.com/mad01/thismoon/issues/34)) ([0256ead](https://github.com/mad01/thismoon/commit/0256ead9e5b60381a2e84f9424d6930e8d7c254c))

## 0.1.0 (2026-07-06)


### Features

* **d-man:** migrate d-man into services/d-man + recipe ([#9](https://github.com/mad01/thismoon/issues/9)) ([b1aa481](https://github.com/mad01/thismoon/commit/b1aa481acde0398b3910064cc636a3f04823baa5))
