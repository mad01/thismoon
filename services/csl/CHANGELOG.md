# Changelog

## [2.0.0](https://github.com/mad01/thismoon/compare/csl/v1.1.0...csl/v2.0.0) (2026-12-19)


### ⚠ BREAKING CHANGES

* move t-man to its own repo ([#757](https://github.com/mad01/thismoon/issues/757))

### Features

* move t-man to its own repo ([#757](https://github.com/mad01/thismoon/issues/757)) ([9b9adc6](https://github.com/mad01/thismoon/commit/9b9adc6692af7dfc4f986177500d838e428aee31))

## [1.1.0](https://github.com/mad01/thismoon/compare/csl/v1.0.1...csl/v1.1.0) (2026-12-18)


### Features

* list the other MCP servers in the MCP registry ([#739](https://github.com/mad01/thismoon/issues/739)) ([e5f37b3](https://github.com/mad01/thismoon/commit/e5f37b3f2fd0e62c2d3f18e74a02bcc09faf5eff))

## [1.0.1](https://github.com/mad01/thismoon/compare/csl/v1.0.0...csl/v1.0.1) (2026-12-18)


### Bug Fixes

* **csl:** turn off lazy fetch in the git csl runs ([#729](https://github.com/mad01/thismoon/issues/729)) ([573da99](https://github.com/mad01/thismoon/commit/573da995ba20acaa9d9074c6df1edda4cd0ade99))

## [1.0.0](https://github.com/mad01/thismoon/compare/csl/v0.49.1...csl/v1.0.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* **csl:** refuse a pull when the repo's own git config names a program ([#718](https://github.com/mad01/thismoon/issues/718))

### Features

* **csl:** refuse a pull when the repo's own git config names a program ([#718](https://github.com/mad01/thismoon/issues/718)) ([4dba0b0](https://github.com/mad01/thismoon/commit/4dba0b0eb9b1227039f46b7fe52089b057a3d147))


### Bug Fixes

* **csl:** csl read picks its repo by the shared one-repo rule ([#721](https://github.com/mad01/thismoon/issues/721)) ([b37742d](https://github.com/mad01/thismoon/commit/b37742d62f1cf0b2a6220ddb74e19e984fd80a6a))

## [0.49.1](https://github.com/mad01/thismoon/compare/csl/v0.49.0...csl/v0.49.1) (2026-12-18)


### Bug Fixes

* **csl:** share one line-range read between read, csl_read and engine ([#719](https://github.com/mad01/thismoon/issues/719)) ([da8ebfc](https://github.com/mad01/thismoon/commit/da8ebfca1fe74eec7875330fa1d733db8f8f9b9e))

## [0.49.0](https://github.com/mad01/thismoon/compare/csl/v0.48.1...csl/v0.49.0) (2026-12-18)


### Features

* **csl:** add a public engine package for importing search ([#716](https://github.com/mad01/thismoon/issues/716)) ([3f351c3](https://github.com/mad01/thismoon/commit/3f351c36f47eb315c82a7e87853466b156f9c04c))

## [0.48.1](https://github.com/mad01/thismoon/compare/csl/v0.48.0...csl/v0.48.1) (2026-12-18)


### Bug Fixes

* **csl:** run git without repo-set fsmonitor and hooks, keep the daemon socket private ([#711](https://github.com/mad01/thismoon/issues/711)) ([83eea89](https://github.com/mad01/thismoon/commit/83eea89823fb94b3f65a31a2999a589a51b31f00))
* **httpserve:** guard csl web and events against foreign hosts and cross-site requests ([#708](https://github.com/mad01/thismoon/issues/708)) ([828c25c](https://github.com/mad01/thismoon/commit/828c25c373d7cda56c414132a548a984f0717b90))

## [0.48.0](https://github.com/mad01/thismoon/compare/csl/v0.47.0...csl/v0.48.0) (2026-12-12)


### Features

* **events:** producers set a kind on their events ([#691](https://github.com/mad01/thismoon/issues/691)) ([43c3b42](https://github.com/mad01/thismoon/commit/43c3b42c469bf5aab64fab4406b957bc13e8c3a1))

## [0.47.0](https://github.com/mad01/thismoon/compare/csl/v0.46.3...csl/v0.47.0) (2026-12-12)


### Features

* **csl:** resume an interrupted ask eval and cap its reruns ([#682](https://github.com/mad01/thismoon/issues/682)) ([6d7bbfb](https://github.com/mad01/thismoon/commit/6d7bbfba6705c170cbcbb9be6345e11ffb04bef3))

## [0.46.3](https://github.com/mad01/thismoon/compare/csl/v0.46.2...csl/v0.46.3) (2026-12-11)


### Bug Fixes

* **deps:** bump Go to 1.27.5, Go modules and action pins ([#665](https://github.com/mad01/thismoon/issues/665)) ([7993210](https://github.com/mad01/thismoon/commit/7993210c73380613bdede5d4d4d2a731d331363f))

## [0.46.2](https://github.com/mad01/thismoon/compare/csl/v0.46.1...csl/v0.46.2) (2026-12-09)


### Bug Fixes

* finish in-flight work on shutdown in moondb, d-man and five services ([#633](https://github.com/mad01/thismoon/issues/633)) ([c426f2a](https://github.com/mad01/thismoon/commit/c426f2ab0103751332977edb7d8c201065db0e66))

## [0.46.1](https://github.com/mad01/thismoon/compare/csl/v0.46.0...csl/v0.46.1) (2026-12-09)


### Bug Fixes

* report errors that csl, suspenders, present and t-man dropped ([#629](https://github.com/mad01/thismoon/issues/629)) ([091b2bc](https://github.com/mad01/thismoon/commit/091b2bc8832b4ee426a25d8074f8e04b90f7610e))

## [0.46.0](https://github.com/mad01/thismoon/compare/csl/v0.45.2...csl/v0.46.0) (2026-12-06)


### Features

* **kit:** check decision record pointers and use one pointer form ([#599](https://github.com/mad01/thismoon/issues/599)) ([7296959](https://github.com/mad01/thismoon/commit/7296959c212cea0c5168ab03c1c426d4198d15a0))

## [0.45.2](https://github.com/mad01/thismoon/compare/csl/v0.45.1...csl/v0.45.2) (2026-12-02)


### Bug Fixes

* **csl:** make the sync lock hold one writer at a time ([#595](https://github.com/mad01/thismoon/issues/595)) ([a968ab2](https://github.com/mad01/thismoon/commit/a968ab2a768f8a603e844476d6a18af4cb4fdee4))

## [0.45.1](https://github.com/mad01/thismoon/compare/csl/v0.45.0...csl/v0.45.1) (2026-12-02)


### Bug Fixes

* **csl:** name repos that are not indexed on every search surface ([#593](https://github.com/mad01/thismoon/issues/593)) ([bb0009d](https://github.com/mad01/thismoon/commit/bb0009d1d5227467c2a9629bb85cb2ef10978075))

## [0.45.0](https://github.com/mad01/thismoon/compare/csl/v0.44.1...csl/v0.45.0) (2026-12-02)


### Features

* **csl:** refresh changed notes on a docs search ([#591](https://github.com/mad01/thismoon/issues/591)) ([378e241](https://github.com/mad01/thismoon/commit/378e241a53836e6313f79f1dc97703b43c203daa))

## [0.44.1](https://github.com/mad01/thismoon/compare/csl/v0.44.0...csl/v0.44.1) (2026-12-02)


### Bug Fixes

* **csl:** build repos a narrowed first search left out of the index ([#588](https://github.com/mad01/thismoon/issues/588)) ([79931c9](https://github.com/mad01/thismoon/commit/79931c93125457a1881d19747025d8e607439b83))

## [0.44.0](https://github.com/mad01/thismoon/compare/csl/v0.43.1...csl/v0.44.0) (2026-12-02)


### Features

* **csl:** add --docs to csl count and the csl_count tool ([#585](https://github.com/mad01/thismoon/issues/585)) ([0581a2d](https://github.com/mad01/thismoon/commit/0581a2dda7a59d57665baebda4432028e831034b))

## [0.43.1](https://github.com/mad01/thismoon/compare/csl/v0.43.0...csl/v0.43.1) (2026-12-02)


### Bug Fixes

* **csl:** allow lost+found beside the models and name extra weights a mismatch ([#584](https://github.com/mad01/thismoon/issues/584)) ([0b54afb](https://github.com/mad01/thismoon/commit/0b54afb8c889a0f6f9feb5f50c54f83ac948d554))

## [0.43.0](https://github.com/mad01/thismoon/compare/csl/v0.42.0...csl/v0.43.0) (2026-12-02)


### Features

* **csl:** pin the docs model by file hash ([#582](https://github.com/mad01/thismoon/issues/582)) ([9c0b3ff](https://github.com/mad01/thismoon/commit/9c0b3ff6d876379b22c7e809ccd09e615942470a))

## [0.42.0](https://github.com/mad01/thismoon/compare/csl/v0.41.0...csl/v0.42.0) (2026-12-02)


### Features

* **csl:** add --docs to keep a lexical search to the docs sources ([#580](https://github.com/mad01/thismoon/issues/580)) ([69e480e](https://github.com/mad01/thismoon/commit/69e480ee8f244b3afced32d3b1740d166a5a47cf))

## [0.41.0](https://github.com/mad01/thismoon/compare/csl/v0.40.0...csl/v0.41.0) (2026-12-01)


### Features

* **csl:** add an opt-in docs index for semantic search over markdown ([#578](https://github.com/mad01/thismoon/issues/578)) ([3b19a52](https://github.com/mad01/thismoon/commit/3b19a52ec9d55062c178f165c35b7dc4d08b778b))

## [0.40.0](https://github.com/mad01/thismoon/compare/csl/v0.39.1...csl/v0.40.0) (2026-11-22)


### Features

* **belt:** add direct-deny-list for deny entries run as direct commands ([#547](https://github.com/mad01/thismoon/issues/547)) ([5a627fd](https://github.com/mad01/thismoon/commit/5a627fdf83e7f4020bd3b962e8e96acfc32bf642))

## [0.39.1](https://github.com/mad01/thismoon/compare/csl/v0.39.0...csl/v0.39.1) (2026-11-13)


### Bug Fixes

* build on Go 1.27.4 for the net/http server crash (GO-2026-6859) ([#489](https://github.com/mad01/thismoon/issues/489)) ([a35778d](https://github.com/mad01/thismoon/commit/a35778db21b0d788cde3e18bd5aecdfddd1a2f97))

## [0.39.0](https://github.com/mad01/thismoon/compare/csl/v0.38.2...csl/v0.39.0) (2026-11-13)


### Features

* **webkit:** date, clock and URL state helpers, DOM tests, narrow header ([#457](https://github.com/mad01/thismoon/issues/457)) ([c79d4b6](https://github.com/mad01/thismoon/commit/c79d4b68cb2fed5de6fa137a53c871e080b15af0))

## [0.38.2](https://github.com/mad01/thismoon/compare/csl/v0.38.1...csl/v0.38.2) (2026-11-13)


### Bug Fixes

* **belt:** read auto memory settings from every source Claude Code reads ([#453](https://github.com/mad01/thismoon/issues/453)) ([cd7f2e5](https://github.com/mad01/thismoon/commit/cd7f2e581de5c216727a389d98662a1a35d77744))

## [0.38.1](https://github.com/mad01/thismoon/compare/csl/v0.38.0...csl/v0.38.1) (2026-11-13)


### Bug Fixes

* **belt:** read-size hint covers worktrees and the csl_ask call fits the file ([#451](https://github.com/mad01/thismoon/issues/451)) ([5e089ea](https://github.com/mad01/thismoon/commit/5e089ea045b023ba8a309a5d0843449cdbccdef3))

## [0.38.0](https://github.com/mad01/thismoon/compare/csl/v0.37.2...csl/v0.38.0) (2026-11-13)


### Features

* **webkit:** shared relative time and duration format helpers ([#445](https://github.com/mad01/thismoon/issues/445)) ([e67364a](https://github.com/mad01/thismoon/commit/e67364ab3e201499055754ebea2f385b5cfc63bd))

## [0.37.2](https://github.com/mad01/thismoon/compare/csl/v0.37.1...csl/v0.37.2) (2026-11-13)


### Bug Fixes

* **belt:** large-read covers linked worktrees and passes files csl skips ([#437](https://github.com/mad01/thismoon/issues/437)) ([986e748](https://github.com/mad01/thismoon/commit/986e748fd5af69c81ca279cbbd6e927245bb6817))

## [0.37.1](https://github.com/mad01/thismoon/compare/csl/v0.37.0...csl/v0.37.1) (2026-11-13)


### Bug Fixes

* **belt:** close follow-ups in doctor, custom guards and loom-pane ([#435](https://github.com/mad01/thismoon/issues/435)) ([483cf68](https://github.com/mad01/thismoon/commit/483cf687d744ce5a04e27a4f33a72b1e4cdd4d9c))

## [0.37.0](https://github.com/mad01/thismoon/compare/csl/v0.36.0...csl/v0.37.0) (2026-11-13)


### Features

* **webkit:** look and keyboard pass across the kit and the service UIs ([#433](https://github.com/mad01/thismoon/issues/433)) ([bc9acbe](https://github.com/mad01/thismoon/commit/bc9acbec9bf4d4b7628c7e0b4d667ff2d215ad4e))

## [0.36.0](https://github.com/mad01/thismoon/compare/csl/v0.35.0...csl/v0.36.0) (2026-11-12)


### Features

* **belt:** skip a memory store Claude Code already loads ([#427](https://github.com/mad01/thismoon/issues/427)) ([c872170](https://github.com/mad01/thismoon/commit/c87217040cd75f0413e0331eac36b8dd4dd52d12))

## [0.35.0](https://github.com/mad01/thismoon/compare/csl/v0.34.0...csl/v0.35.0) (2026-11-12)


### Features

* **belt:** refuse rm on temp-only targets and point to toss-bin ([#424](https://github.com/mad01/thismoon/issues/424)) ([f712de8](https://github.com/mad01/thismoon/commit/f712de894294c732792b56681fb0496b11b581cd))

## [0.34.0](https://github.com/mad01/thismoon/compare/csl/v0.33.0...csl/v0.34.0) (2026-11-10)


### Features

* **csl:** temporary index for git worktrees, no event for no-op syncs ([a88f7bf](https://github.com/mad01/thismoon/commit/a88f7bf0ec44509dfde5dea1ea1431288ba0174e))


### Bug Fixes

* **csl:** retry tombstone deletes and rebuild when a file changed mid-build ([0065170](https://github.com/mad01/thismoon/commit/0065170d9ed424815d82ed390c403394983c430d))

## [0.33.0](https://github.com/mad01/thismoon/compare/csl/v0.32.1...csl/v0.33.0) (2026-11-03)


### Features

* **csl:** docs --claude-md --cli prints a CLI-only rules fragment ([#380](https://github.com/mad01/thismoon/issues/380)) ([7f72ca5](https://github.com/mad01/thismoon/commit/7f72ca5984c652422422c540800648ec14ad638b))

## [0.32.1](https://github.com/mad01/thismoon/compare/csl/v0.32.0...csl/v0.32.1) (2026-11-02)


### Bug Fixes

* **csl:** re-oracle the belt-sweep-readsize-cross ask case ([#370](https://github.com/mad01/thismoon/issues/370)) ([8af920d](https://github.com/mad01/thismoon/commit/8af920de0bed0934cdc99bdc4942b893d64442f2))
* **csl:** route catalogspec and semantic file opens through repopath.Resolve ([#374](https://github.com/mad01/thismoon/issues/374)) ([0285053](https://github.com/mad01/thismoon/commit/0285053354808bd8960df76b161c2f68c4224fe2))

## [0.32.0](https://github.com/mad01/thismoon/compare/csl/v0.31.0...csl/v0.32.0) (2026-11-01)


### Features

* **belt:** fire read-size after a whole-file csl_read ([#363](https://github.com/mad01/thismoon/issues/363)) ([d2952c2](https://github.com/mad01/thismoon/commit/d2952c2afe785ad7bda11b4d4b847161671107de))
* **csl:** add csl_ask, a bulk reader over search-selected files ([#359](https://github.com/mad01/thismoon/issues/359)) ([49440b3](https://github.com/mad01/thismoon/commit/49440b3114c5c8e4616fca21141a88499656abf1))
* **csl:** add opus55 and fable51 arms to the ask eval ([#367](https://github.com/mad01/thismoon/issues/367)) ([06213c9](https://github.com/mad01/thismoon/commit/06213c90ad6a5da388c462925e46a09e6161eca3))
* **csl:** add the csl_ask worker-quality eval ([#354](https://github.com/mad01/thismoon/issues/354)) ([51c75ab](https://github.com/mad01/thismoon/commit/51c75ab097c251c60ddc9056fca822361d8889d4))
* **csl:** make csl_ask alwaysLoad and name it in csl_read ([#362](https://github.com/mad01/thismoon/issues/362)) ([96061c2](https://github.com/mad01/thismoon/commit/96061c2d27337d2603620d6111620322328dfeb1))
* **kit:** add kit/llm, the shared hosted-model backend ([#355](https://github.com/mad01/thismoon/issues/355)) ([1f46d58](https://github.com/mad01/thismoon/commit/1f46d580d4813346d8ff1008feab78b14fbb71df))

## [0.31.0](https://github.com/mad01/thismoon/compare/csl/v0.30.0...csl/v0.31.0) (2026-10-30)


### Features

* **csl:** count --names lists every matching group, one per line ([#352](https://github.com/mad01/thismoon/issues/352)) ([c91a6f9](https://github.com/mad01/thismoon/commit/c91a6f91864f159826d0bb978ff385c16f1a89ab))

## [0.30.0](https://github.com/mad01/thismoon/compare/csl/v0.29.0...csl/v0.30.0) (2026-10-29)


### Features

* **csl:** add csl_search_multi to run independent queries in one call ([#345](https://github.com/mad01/thismoon/issues/345)) ([f22f33c](https://github.com/mad01/thismoon/commit/f22f33c37d274ad492f0302aa38036c001a6514d))
* **csl:** CLI search gets the zero-result hint, relaxed retry, shape check and case-insensitive --repo ([#342](https://github.com/mad01/thismoon/issues/342)) ([9862985](https://github.com/mad01/thismoon/commit/98629858ae7576217fec1ca8c616ff19e3b978b6))
* **csl:** nudge parallel calls in the MCP instructions and tool descriptions ([#335](https://github.com/mad01/thismoon/issues/335)) ([170bdc5](https://github.com/mad01/thismoon/commit/170bdc53532ff43b9656d873d6049e6cd1d5d922))
* **csl:** one CLI-first csl rules fragment, linked to ~/.claude/CLAUDE.csl.md ([b459fde](https://github.com/mad01/thismoon/commit/b459fdefc61862dcbcda18d8aac3ae875d251f98))


### Bug Fixes

* **csl:** gate every cheat-sheet block and align the fragment rules ([f5e5dcf](https://github.com/mad01/thismoon/commit/f5e5dcff526897575d2a1f9789bc47dc990c3ff1))
* **csl:** keep every caller-supplied file path inside the repo ([#346](https://github.com/mad01/thismoon/issues/346)) ([a4f2dca](https://github.com/mad01/thismoon/commit/a4f2dca519eccce2b98477f540fa0b500cecba09))
* **csl:** outline says when it is cut and the next limit to pass ([#341](https://github.com/mad01/thismoon/issues/341)) ([d6f87f9](https://github.com/mad01/thismoon/commit/d6f87f9547750dc7826da5c5228adf796dad85f3))
* **csl:** read search --repo as a regex in the in-process fallback ([e20ac18](https://github.com/mad01/thismoon/commit/e20ac1814fff800b390bc953952987921f766bf7))

## [0.29.0](https://github.com/mad01/thismoon/compare/csl/v0.28.0...csl/v0.29.0) (2026-10-25)


### Features

* **sandbox:** render srt settings from access manifests beside the code ([#278](https://github.com/mad01/thismoon/issues/278)) ([04f6c54](https://github.com/mad01/thismoon/commit/04f6c54bc5cc3ff7cb534e1bbbe2f7474190f050))

## [0.28.0](https://github.com/mad01/thismoon/compare/csl/v0.27.0...csl/v0.28.0) (2026-10-21)


### Features

* **csl:** load core search tools without tool search ([#247](https://github.com/mad01/thismoon/issues/247)) ([233206b](https://github.com/mad01/thismoon/commit/233206b1223cca891e61a0015bb12c6b8e667075))

## [0.27.0](https://github.com/mad01/thismoon/compare/csl/v0.26.0...csl/v0.27.0) (2026-10-13)


### Features

* report program status (OSC 7501) from the long-running commands ([#215](https://github.com/mad01/thismoon/issues/215)) ([8db8ae9](https://github.com/mad01/thismoon/commit/8db8ae9a8e576e714b77ac50f753a53a65d4e1d4))


### Bug Fixes

* **csl:** bound sync pulls with a timeout that kills the process tree ([#213](https://github.com/mad01/thismoon/issues/213)) ([f0dd2ef](https://github.com/mad01/thismoon/commit/f0dd2ef1302b12b036663ca612ff01e6d62ce7db))
* **csl:** prune shards of repos discovery no longer returns ([#214](https://github.com/mad01/thismoon/issues/214)) ([784c14d](https://github.com/mad01/thismoon/commit/784c14d007ad317d1082c2d3458e10c6a85f2d43))
* **csl:** reindex fingerprint-stale repos on sync ([#211](https://github.com/mad01/thismoon/issues/211)) ([ad87803](https://github.com/mad01/thismoon/commit/ad87803af87937a33cdbc95ff1f7f32b34337a89))

## [0.26.0](https://github.com/mad01/thismoon/compare/csl/v0.25.1...csl/v0.26.0) (2026-10-02)


### Features

* **services:** link the themes page from the deps, events, keeper-of-facts, speak and status shells ([1c8aac9](https://github.com/mad01/thismoon/commit/1c8aac9e8527bf379910401a798c02960d804451))

## [0.25.1](https://github.com/mad01/thismoon/compare/csl/v0.25.0...csl/v0.25.1) (2026-09-30)


### Bug Fixes

* **csl:** hold the sync lock in every index writer ([#161](https://github.com/mad01/thismoon/issues/161)) ([9dd17e6](https://github.com/mad01/thismoon/commit/9dd17e6ad8cd8dff2378e76ea2c144c9ec0d598c))
* **csl:** split sym: alternations into one symbol term per name ([#162](https://github.com/mad01/thismoon/issues/162)) ([2a9cea1](https://github.com/mad01/thismoon/commit/2a9cea106725eb9ecf8d40e9410eccf465778e07))

## [0.25.0](https://github.com/mad01/thismoon/compare/csl/v0.24.0...csl/v0.25.0) (2026-09-17)


### Features

* **csl:** index .github and .claude via a hidden-directory allowlist ([#102](https://github.com/mad01/thismoon/issues/102)) ([aa8a9b3](https://github.com/mad01/thismoon/commit/aa8a9b31e48ee6ef35da6278f48da03e361a627a))

## [0.24.0](https://github.com/mad01/thismoon/compare/csl/v0.23.0...csl/v0.24.0) (2026-09-16)


### Features

* **csl:** symbol index, chunk blocks, zero-result repair and outline tool ([#100](https://github.com/mad01/thismoon/issues/100)) ([43b637b](https://github.com/mad01/thismoon/commit/43b637bff2a7305739325e75fa7eca94d3202a83))

## [0.23.0](https://github.com/mad01/thismoon/compare/csl/v0.22.0...csl/v0.23.0) (2026-09-15)


### Features

* **csl:** make the repo picker's selected row readable and its query editable ([#96](https://github.com/mad01/thismoon/issues/96)) ([3d5e937](https://github.com/mad01/thismoon/commit/3d5e937c84dbbfeeb839e83f538f243461743215))

## [0.22.0](https://github.com/mad01/thismoon/compare/csl/v0.21.0...csl/v0.22.0) (2026-09-12)


### Features

* annotate MCP tools, gate csl semantic tools on config, bump go-sdk to v1.8.0-pre.2 ([82ec8c4](https://github.com/mad01/thismoon/commit/82ec8c4898885b97945f2dc08edcf6584040814c))
* **csl:** gate semantic tools on config and annotate MCP tools ([df52c9f](https://github.com/mad01/thismoon/commit/df52c9f413887265d1aba3ee601b13031060dda4))

## [0.21.0](https://github.com/mad01/thismoon/compare/csl/v0.20.0...csl/v0.21.0) (2026-09-12)


### Features

* **csl:** find repos by catalog owner, system, and component ([#92](https://github.com/mad01/thismoon/issues/92)) ([e2d5b5d](https://github.com/mad01/thismoon/commit/e2d5b5dfea426fe4368dec95d39f1c04a6fe451e))

## [0.20.0](https://github.com/mad01/thismoon/compare/csl/v0.19.0...csl/v0.20.0) (2026-09-12)


### Features

* **csl:** add response_format to every MCP tool ([#90](https://github.com/mad01/thismoon/issues/90)) ([663f9c1](https://github.com/mad01/thismoon/commit/663f9c1869a00c0ce3db61aa04f1af542f73ce4a))

## [0.19.0](https://github.com/mad01/thismoon/compare/csl/v0.18.2...csl/v0.19.0) (2026-09-11)


### Features

* **csl:** explain dropped repos, doctor discovery, docs --claude-md, shell-init ([24ce029](https://github.com/mad01/thismoon/commit/24ce02941c92df2f53a7512f89a74c4aa35a2869))

## [0.18.2](https://github.com/mad01/thismoon/compare/csl/v0.18.1...csl/v0.18.2) (2026-09-07)


### Bug Fixes

* **csl:** apply the repo exclude list to every search and health surface ([#74](https://github.com/mad01/thismoon/issues/74)) ([7d91cc3](https://github.com/mad01/thismoon/commit/7d91cc3b7d3ccdde7087d7b3147f341e27afb955))

## [0.18.1](https://github.com/mad01/thismoon/compare/csl/v0.18.0...csl/v0.18.1) (2026-09-07)


### Bug Fixes

* **csl:** stabilize search offset paging with a constant rank cap ([#72](https://github.com/mad01/thismoon/issues/72)) ([f3ddc8b](https://github.com/mad01/thismoon/commit/f3ddc8b6f473a84c70dd118dad65fd0a3be118b9))

## [0.18.0](https://github.com/mad01/thismoon/compare/csl/v0.17.0...csl/v0.18.0) (2026-09-07)


### Features

* **csl-web:** disable semantic and hybrid modes when semantic is off ([#69](https://github.com/mad01/thismoon/issues/69)) ([0819a31](https://github.com/mad01/thismoon/commit/0819a31ba8fc86272d421a21927ebd5189385e49))
* **csl:** scale health, refresh, and search for large repo fleets ([#71](https://github.com/mad01/thismoon/issues/71)) ([771f61c](https://github.com/mad01/thismoon/commit/771f61c4659719efb5f76b7b9f8c3066803929e3))

## [0.17.0](https://github.com/mad01/thismoon/compare/csl/v0.16.0...csl/v0.17.0) (2026-09-07)


### Features

* **csl:** resolve git worktrees in repo finder ([#66](https://github.com/mad01/thismoon/issues/66)) ([19b1247](https://github.com/mad01/thismoon/commit/19b12471f1b2a8835eb7b234a47dca2ff880f7f5))

## [0.16.0](https://github.com/mad01/thismoon/compare/csl/v0.15.0...csl/v0.16.0) (2026-08-29)


### Features

* **csl:** zero-config first run, probe-based state resolution ([779bf67](https://github.com/mad01/thismoon/commit/779bf67166fca202cf35426b6a630d672c6dcc0f))

## [0.15.0](https://github.com/mad01/thismoon/compare/csl/v0.14.3...csl/v0.15.0) (2026-08-29)


### Features

* **csl:** config overrides, state separation, effective base URL, doctor checks ([2e0531e](https://github.com/mad01/thismoon/commit/2e0531e9cd6fb388723b4c0433328bae47201f7d))

## [0.14.3](https://github.com/mad01/thismoon/compare/csl/v0.14.2...csl/v0.14.3) (2026-08-27)


### Bug Fixes

* **humanizer:** make dead vale rules fire, add dash-substitute rule, align CLI json with MCP payload ([13fd610](https://github.com/mad01/thismoon/commit/13fd6103fca45c7a0a4c90e81d1e96b3fb73a46f))

## [0.14.2](https://github.com/mad01/thismoon/compare/csl/v0.14.1...csl/v0.14.2) (2026-08-25)


### Bug Fixes

* **csl:** actionable zero-result notes and ambiguous-repo suggestion (MAD-303, MAD-304) ([c03fe72](https://github.com/mad01/thismoon/commit/c03fe72256c7f56402e873fcbb2b4aa25dbb5656))
* MCP tool-call reliability fixes from the 30-day session audit (MAD-300) ([bdd66e4](https://github.com/mad01/thismoon/commit/bdd66e4e34306ad3180a5c2f5ddc06141aa9fb42))

## [0.14.1](https://github.com/mad01/thismoon/compare/csl/v0.14.0...csl/v0.14.1) (2026-08-25)


### Bug Fixes

* **csl:** take the sync lock in the ad-hoc index writers ([#4](https://github.com/mad01/thismoon/issues/4)) ([9259562](https://github.com/mad01/thismoon/commit/9259562f77f128b807abd92d15bc093f11f15c97))

## [0.14.0](https://github.com/mad01/thismoon/compare/csl/v0.13.0...csl/v0.14.0) (2026-08-25)


### Features

* **csl:** background index refresh when the web service is running (MAD-313) ([#2](https://github.com/mad01/thismoon/issues/2)) ([fc25fd9](https://github.com/mad01/thismoon/commit/fc25fd9a2c56a96b94b21f19bad8426562f7284b))

## [0.13.0](https://github.com/mad01/thismoon/compare/csl/v0.12.0...csl/v0.13.0) (2026-08-22)


### Features

* in-band hints on zero-result MCP tool responses ([#176](https://github.com/mad01/thismoon/issues/176)) ([f48f1b0](https://github.com/mad01/thismoon/commit/f48f1b0c9f278f081a457555f8f7716bfc229f4f))

## [0.12.0](https://github.com/mad01/thismoon/compare/csl/v0.11.0...csl/v0.12.0) (2026-08-22)


### Features

* doctor contract for serve-bearing components (ADR-0009 wave 2) ([#174](https://github.com/mad01/thismoon/issues/174)) ([1e68bf4](https://github.com/mad01/thismoon/commit/1e68bf47c522c671828c2cd05fa5ea5ef20e0d87))

## [0.11.0](https://github.com/mad01/thismoon/compare/csl/v0.10.0...csl/v0.11.0) (2026-08-22)


### Features

* agent-facing operating docs across all components (ADR-0009) ([#172](https://github.com/mad01/thismoon/issues/172)) ([d52b48a](https://github.com/mad01/thismoon/commit/d52b48a5983e3c3f3ed8d1d1f30d269c326f5bee))

## [0.10.0](https://github.com/mad01/thismoon/compare/csl/v0.9.0...csl/v0.10.0) (2026-08-17)


### Features

* **csl:** fleet repo-health report and file-view portal (MAD-224) ([#134](https://github.com/mad01/thismoon/issues/134)) ([72eef81](https://github.com/mad01/thismoon/commit/72eef81b975e71500e788b172d9cdb68d81cfc76))

## [0.9.0](https://github.com/mad01/thismoon/compare/csl/v0.8.0...csl/v0.9.0) (2026-08-13)


### Features

* **csl:** add config command ([515467c](https://github.com/mad01/thismoon/commit/515467c97459a3a1779754ba6ba8d99c44700e1d))
* shared buildinfo package — commit/tag/build time in version and /version across all components ([#125](https://github.com/mad01/thismoon/issues/125)) ([3fc9af5](https://github.com/mad01/thismoon/commit/3fc9af5f3014052300da6ab55325190623867d96))

## [0.8.0](https://github.com/mad01/thismoon/compare/csl/v0.7.2...csl/v0.8.0) (2026-07-18)


### Features

* **csl:** ship repo-sync and repo shell functions via the ralph recipe ([#99](https://github.com/mad01/thismoon/issues/99)) ([3c7259c](https://github.com/mad01/thismoon/commit/3c7259c049856511e580bec7ea42774636bd3694))

## [0.7.2](https://github.com/mad01/thismoon/compare/csl/v0.7.1...csl/v0.7.2) (2026-07-15)


### Bug Fixes

* **csl:** serve the web UI when the config file is missing ([#93](https://github.com/mad01/thismoon/issues/93)) ([ff0942c](https://github.com/mad01/thismoon/commit/ff0942c7d349e35de5c4aebb4e4e3e16fc99c3f3))

## [0.7.1](https://github.com/mad01/thismoon/compare/csl/v0.7.0...csl/v0.7.1) (2026-07-15)


### Miscellaneous Chores

* **csl:** note prebuilt release tarballs in the README ([#85](https://github.com/mad01/thismoon/issues/85)) ([4ec5a8e](https://github.com/mad01/thismoon/commit/4ec5a8e4461eb44c3df94c4208448337398fd816))

## [0.7.0](https://github.com/mad01/thismoon/compare/csl/v0.6.0...csl/v0.7.0) (2026-07-12)


### Features

* **csl:** default embed model to jina-code-v2 ([#59](https://github.com/mad01/thismoon/issues/59)) ([36220da](https://github.com/mad01/thismoon/commit/36220dae39651d8db31b6a931a6dcac938c06011))

## [0.6.0](https://github.com/mad01/thismoon/compare/csl/v0.5.0...csl/v0.6.0) (2026-07-11)


### Features

* **csl:** filter build output, vendor trees, and model data from semantic indexing ([#57](https://github.com/mad01/thismoon/issues/57)) ([16ca86e](https://github.com/mad01/thismoon/commit/16ca86e172c7ac3b18e891368ddbb2e64235be8f))

## [0.5.0](https://github.com/mad01/thismoon/compare/csl/v0.4.1...csl/v0.5.0) (2026-07-11)


### Features

* **csl:** embed via ollama, drop hugot ([#54](https://github.com/mad01/thismoon/issues/54)) ([cfd53eb](https://github.com/mad01/thismoon/commit/cfd53ebebe0b0b644d1ba73893031217e9be88b5))

## [0.4.1](https://github.com/mad01/thismoon/compare/csl/v0.4.0...csl/v0.4.1) (2026-07-10)


### Bug Fixes

* **csl:** apply the exclude list to lexical index paths ([#52](https://github.com/mad01/thismoon/issues/52)) ([990501d](https://github.com/mad01/thismoon/commit/990501ddd363520fad92faca4ee45a9e8b09a8f4))

## [0.4.0](https://github.com/mad01/thismoon/compare/csl/v0.3.0...csl/v0.4.0) (2026-07-10)


### Features

* **csl:** tree-sitter chunking for hcl, bash, dockerfile, markdown, protobuf, sql, yaml ([#49](https://github.com/mad01/thismoon/issues/49)) ([3bf97a0](https://github.com/mad01/thismoon/commit/3bf97a057b5897027823b91726a8b373ccc019b0))


### Bug Fixes

* **csl:** rebuild semantic stores when the chunker version changes ([#51](https://github.com/mad01/thismoon/issues/51)) ([cf1f2aa](https://github.com/mad01/thismoon/commit/cf1f2aab742cbe68d661bdcf6d042b58103db865))

## [0.3.0](https://github.com/mad01/thismoon/compare/csl/v0.2.0...csl/v0.3.0) (2026-07-10)


### Features

* **csl:** symbol-aware Java chunking with per-method chunks ([#47](https://github.com/mad01/thismoon/issues/47)) ([7462263](https://github.com/mad01/thismoon/commit/7462263258dea7bb187c6517ea438cb08d0d337c))

## [0.2.0](https://github.com/mad01/thismoon/compare/csl/v0.1.0...csl/v0.2.0) (2026-07-07)


### Features

* migrate csl + catalog into the monorepo ([#15](https://github.com/mad01/thismoon/issues/15)) ([15d3f0a](https://github.com/mad01/thismoon/commit/15d3f0aa7878787457ee4616fd95d2dcce6c26a0))
