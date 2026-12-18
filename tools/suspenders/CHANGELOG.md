# Changelog

## [1.0.0](https://github.com/mad01/thismoon/compare/suspenders/v0.13.0...suspenders/v1.0.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* **suspenders:** count a repo's suppressions only in trusted repos ([#732](https://github.com/mad01/thismoon/issues/732))

### Features

* **suspenders:** count a repo's suppressions only in trusted repos ([#732](https://github.com/mad01/thismoon/issues/732)) ([d6b516b](https://github.com/mad01/thismoon/commit/d6b516bfbfc8950f5500b5feb8791a28f7510fb5))

## [0.13.0](https://github.com/mad01/thismoon/compare/suspenders/v0.12.10...suspenders/v0.13.0) (2026-12-12)


### Features

* **events:** producers set a kind on their events ([#691](https://github.com/mad01/thismoon/issues/691)) ([43c3b42](https://github.com/mad01/thismoon/commit/43c3b42c469bf5aab64fab4406b957bc13e8c3a1))

## [0.12.10](https://github.com/mad01/thismoon/compare/suspenders/v0.12.9...suspenders/v0.12.10) (2026-12-11)


### Bug Fixes

* **deps:** bump zoekt, glob, the k8s client, esbuild and typescript ([#668](https://github.com/mad01/thismoon/issues/668)) ([8212734](https://github.com/mad01/thismoon/commit/82127340f2b75843e3f73e3f15b01bb4e6663ca4))

## [0.12.9](https://github.com/mad01/thismoon/compare/suspenders/v0.12.8...suspenders/v0.12.9) (2026-12-11)


### Bug Fixes

* **deps:** bump Go to 1.27.5, Go modules and action pins ([#665](https://github.com/mad01/thismoon/issues/665)) ([7993210](https://github.com/mad01/thismoon/commit/7993210c73380613bdede5d4d4d2a731d331363f))

## [0.12.8](https://github.com/mad01/thismoon/compare/suspenders/v0.12.7...suspenders/v0.12.8) (2026-12-09)


### Bug Fixes

* **suspenders:** plain scan checks a symlink's link text, not its target ([#654](https://github.com/mad01/thismoon/issues/654)) ([0fc956c](https://github.com/mad01/thismoon/commit/0fc956c47b264eb74a9370b1910d1af1e83aa130))

## [0.12.7](https://github.com/mad01/thismoon/compare/suspenders/v0.12.6...suspenders/v0.12.7) (2026-12-09)


### Bug Fixes

* **suspenders:** history scan follows file_patterns, plain scan handles submodules ([#651](https://github.com/mad01/thismoon/issues/651)) ([7fe0e60](https://github.com/mad01/thismoon/commit/7fe0e60a31a1c3876c85ea496791833f5db23b0c))

## [0.12.6](https://github.com/mad01/thismoon/compare/suspenders/v0.12.5...suspenders/v0.12.6) (2026-12-09)


### Bug Fixes

* **suspenders:** close guard gaps for binary-marked files, paths, typechanges and submodules ([#645](https://github.com/mad01/thismoon/issues/645)) ([bcca886](https://github.com/mad01/thismoon/commit/bcca8865ffd6af668c30089bf461e41decbe16b6))

## [0.12.5](https://github.com/mad01/thismoon/compare/suspenders/v0.12.4...suspenders/v0.12.5) (2026-12-09)


### Bug Fixes

* **secretscan:** skip references and word placeholders ([#642](https://github.com/mad01/thismoon/issues/642)) ([b346e57](https://github.com/mad01/thismoon/commit/b346e57927b8a90b776a6af35ee6427b74ca3750))

## [0.12.4](https://github.com/mad01/thismoon/compare/suspenders/v0.12.3...suspenders/v0.12.4) (2026-12-09)


### Bug Fixes

* **suspenders:** read git's plain diff in the guard and check lines that start with ++ ([#639](https://github.com/mad01/thismoon/issues/639)) ([e57f560](https://github.com/mad01/thismoon/commit/e57f5605938d45ee42b0381d0066c2d36ab4f0aa))

## [0.12.3](https://github.com/mad01/thismoon/compare/suspenders/v0.12.2...suspenders/v0.12.3) (2026-12-09)


### Bug Fixes

* **suspenders:** stop skipping hooks and guard checks on patterns and file names ([#635](https://github.com/mad01/thismoon/issues/635)) ([a654d4e](https://github.com/mad01/thismoon/commit/a654d4e6b6a87628093cbb622d83f01f9e8187f3))

## [0.12.2](https://github.com/mad01/thismoon/compare/suspenders/v0.12.1...suspenders/v0.12.2) (2026-12-09)


### Bug Fixes

* report errors that csl, suspenders, present and t-man dropped ([#629](https://github.com/mad01/thismoon/issues/629)) ([091b2bc](https://github.com/mad01/thismoon/commit/091b2bc8832b4ee426a25d8074f8e04b90f7610e))

## [0.12.1](https://github.com/mad01/thismoon/compare/suspenders/v0.12.0...suspenders/v0.12.1) (2026-12-06)


### Bug Fixes

* **suspenders:** fail closed on a guard error and on a broken or invalid config ([#610](https://github.com/mad01/thismoon/issues/610)) ([4bee20a](https://github.com/mad01/thismoon/commit/4bee20a011cab4b681a4963e5ecdde8e9c08cc4e))

## [0.12.0](https://github.com/mad01/thismoon/compare/suspenders/v0.11.5...suspenders/v0.12.0) (2026-12-06)


### Features

* **kit:** check decision record pointers and use one pointer form ([#599](https://github.com/mad01/thismoon/issues/599)) ([7296959](https://github.com/mad01/thismoon/commit/7296959c212cea0c5168ab03c1c426d4198d15a0))

## [0.11.5](https://github.com/mad01/thismoon/compare/suspenders/v0.11.4...suspenders/v0.11.5) (2026-11-20)


### Performance Improvements

* **suspenders:** read staged files in three git calls ([#520](https://github.com/mad01/thismoon/issues/520)) ([7f1e09a](https://github.com/mad01/thismoon/commit/7f1e09abd759c8f72153807ee1e574d45b32052e))

## [0.11.4](https://github.com/mad01/thismoon/compare/suspenders/v0.11.3...suspenders/v0.11.4) (2026-11-20)


### Bug Fixes

* **suspenders:** detect Google OAuth client secrets and quoted JSON keys ([#513](https://github.com/mad01/thismoon/issues/513)) ([820f1b2](https://github.com/mad01/thismoon/commit/820f1b256df7f9843c4f7dc05a1d6514ea0289bd))

## [0.11.3](https://github.com/mad01/thismoon/compare/suspenders/v0.11.2...suspenders/v0.11.3) (2026-11-13)


### Bug Fixes

* build on Go 1.27.4 for the net/http server crash (GO-2026-6859) ([#489](https://github.com/mad01/thismoon/issues/489)) ([a35778d](https://github.com/mad01/thismoon/commit/a35778db21b0d788cde3e18bd5aecdfddd1a2f97))

## [0.11.2](https://github.com/mad01/thismoon/compare/suspenders/v0.11.1...suspenders/v0.11.2) (2026-11-03)


### Documentation

* **suspenders:** README rule count is 85 after the OpenRouter rule ([eb11e87](https://github.com/mad01/thismoon/commit/eb11e87d651117fabb8bf843dc8c91673c2210cd))

## [0.11.1](https://github.com/mad01/thismoon/compare/suspenders/v0.11.0...suspenders/v0.11.1) (2026-09-23)


### Bug Fixes

* **suspenders:** let quoted variable references pass the generic rule ([#129](https://github.com/mad01/thismoon/issues/129)) ([1606e1a](https://github.com/mad01/thismoon/commit/1606e1afa1c0ef6d12279fd20357c12f0cefe636))

## [0.11.0](https://github.com/mad01/thismoon/compare/suspenders/v0.10.0...suspenders/v0.11.0) (2026-09-09)


### Features

* **belt,suspenders:** one shared internal-names file, doctor warnings, publish floor ([ac0c42d](https://github.com/mad01/thismoon/commit/ac0c42d510d7e5affaca1af163d2a7e213caa34c))
* **suspenders:** include shared names files and honor allow_phrases ([edb870d](https://github.com/mad01/thismoon/commit/edb870db15ed3d87ead8874098f0c0fb40f5604a))

## [0.10.0](https://github.com/mad01/thismoon/compare/suspenders/v0.9.0...suspenders/v0.10.0) (2026-09-01)


### Features

* **suspenders:** block OpenRouter API keys (sk-or-v1-) ([8459064](https://github.com/mad01/thismoon/commit/8459064cb188617bfab09da36b46db2fb8417da8))

## [0.9.0](https://github.com/mad01/thismoon/compare/suspenders/v0.8.0...suspenders/v0.9.0) (2026-08-29)


### Features

* **suspenders:** drop write-on-load, add config init, resolve paths via confdir ([1567746](https://github.com/mad01/thismoon/commit/1567746100ffe7356927b03e2d79acf71da5618c))

## [0.8.0](https://github.com/mad01/thismoon/compare/suspenders/v0.7.0...suspenders/v0.8.0) (2026-08-22)


### Features

* doctor contract for serve-bearing components (ADR-0009 wave 2) ([#174](https://github.com/mad01/thismoon/issues/174)) ([1e68bf4](https://github.com/mad01/thismoon/commit/1e68bf47c522c671828c2cd05fa5ea5ef20e0d87))

## [0.7.0](https://github.com/mad01/thismoon/compare/suspenders/v0.6.0...suspenders/v0.7.0) (2026-08-22)


### Features

* agent-facing operating docs across all components (ADR-0009) ([#172](https://github.com/mad01/thismoon/issues/172)) ([d52b48a](https://github.com/mad01/thismoon/commit/d52b48a5983e3c3f3ed8d1d1f30d269c326f5bee))

## [0.6.0](https://github.com/mad01/thismoon/compare/suspenders/v0.5.0...suspenders/v0.6.0) (2026-08-14)


### Features

* **suspenders:** derive org and repo blocked names as separate segments ([f1749bf](https://github.com/mad01/thismoon/commit/f1749bfc950223d6839441c3390ebf3b018fd187))


### Bug Fixes

* **suspenders:** disable background git maintenance in history tests ([4cfcb03](https://github.com/mad01/thismoon/commit/4cfcb03da277aa0395a326b73364460869df3c5b))

## [0.5.0](https://github.com/mad01/thismoon/compare/suspenders/v0.4.0...suspenders/v0.5.0) (2026-08-13)


### Features

* shared buildinfo package — commit/tag/build time in version and /version across all components ([#125](https://github.com/mad01/thismoon/issues/125)) ([3fc9af5](https://github.com/mad01/thismoon/commit/3fc9af5f3014052300da6ab55325190623867d96))
* **suspenders:** show effective config in config command, move reference to --help ([3b9f9e3](https://github.com/mad01/thismoon/commit/3b9f9e350dfefd3ba22b0a5d8ee3ebfeab37306c))

## [0.4.0](https://github.com/mad01/thismoon/compare/suspenders/v0.3.3...suspenders/v0.4.0) (2026-08-13)


### Features

* **suspenders:** add config reference command ([00bd004](https://github.com/mad01/thismoon/commit/00bd0041929c3cf8f0205b3c5f51fd9eace02d35))
* **suspenders:** add doctor command ([ded36b6](https://github.com/mad01/thismoon/commit/ded36b6c3f237ee6f1ef3109dd4d865b82915c16))

## [0.3.3](https://github.com/mad01/thismoon/compare/suspenders/v0.3.2...suspenders/v0.3.3) (2026-07-18)


### Bug Fixes

* **suspenders:** scan plain directories, not just git working trees ([#97](https://github.com/mad01/thismoon/issues/97)) ([e798074](https://github.com/mad01/thismoon/commit/e7980741a4da3bf1ab3da933190bfb7c16446673))

## [0.3.2](https://github.com/mad01/thismoon/compare/suspenders/v0.3.1...suspenders/v0.3.2) (2026-07-15)


### Bug Fixes

* **suspenders:** move the version var to internal/cli so release ldflags land ([#89](https://github.com/mad01/thismoon/issues/89)) ([aacd2b1](https://github.com/mad01/thismoon/commit/aacd2b1ee26847be5c4c4247bc101bd5d6b30781))

## [0.3.1](https://github.com/mad01/thismoon/compare/suspenders/v0.3.0...suspenders/v0.3.1) (2026-07-10)


### Bug Fixes

* **suspenders:** exempt repos matching exclude globs from the guard ([#42](https://github.com/mad01/thismoon/issues/42)) ([98f7989](https://github.com/mad01/thismoon/commit/98f798930ea43ba1462d762e138fff4aa33ba749))

## [0.3.0](https://github.com/mad01/thismoon/compare/suspenders/v0.2.1...suspenders/v0.3.0) (2026-07-10)


### Features

* **suspenders:** layer per-repo guard overrides from .suspenders.yaml ([cef7cc4](https://github.com/mad01/thismoon/commit/cef7cc40122dd9586f680858fc086c56102dd028))
* **suspenders:** per-repo guard overrides and case-insensitive guard allowlist ([#41](https://github.com/mad01/thismoon/issues/41)) ([cef7cc4](https://github.com/mad01/thismoon/commit/cef7cc40122dd9586f680858fc086c56102dd028))


### Bug Fixes

* **suspenders:** match guard allowlist case-insensitively ([cef7cc4](https://github.com/mad01/thismoon/commit/cef7cc40122dd9586f680858fc086c56102dd028))
* **suspenders:** skip tracked symlinks to directories in scan ([#40](https://github.com/mad01/thismoon/issues/40)) ([14a694f](https://github.com/mad01/thismoon/commit/14a694fca56bc0e43461d48e21eb72e329495126))

## [0.2.1](https://github.com/mad01/thismoon/compare/suspenders/v0.2.0...suspenders/v0.2.1) (2026-07-07)


### Bug Fixes

* suspenders history scan now honors .suspenders.yaml path globs ([f87ca66](https://github.com/mad01/thismoon/commit/f87ca6603de3efc86026a7548fb8ed2cf57181ba))

## [0.2.0](https://github.com/mad01/thismoon/compare/suspenders/v0.1.0...suspenders/v0.2.0) (2026-07-07)


### Features

* MAD-215 migrate suspenders into tools/suspenders ([#24](https://github.com/mad01/thismoon/issues/24)) ([6bfda01](https://github.com/mad01/thismoon/commit/6bfda01fa17f5c2cf3d7f19645a99821a3ac00e9))
