# Changelog

## [0.2.0](https://github.com/cwrau/aoe-plugin-wakeup/compare/v0.1.0...v0.2.0) (2026-12-25)


### ⚠ BREAKING CHANGES

* require plugin API 53, where the host's plugin prompt now lives
* require plugin API 52, where the host's plugin prompt now lives
* require plugin API 51, where the host's plugin prompt now lives
* require plugin API 50, where the host's plugin prompt now lives
* require plugin API 44, where the host's plugin prompt now lives
* ask the user through the host's plugin prompt instead of an approval queue

### Features

* answer mcp.servers.list with every server the plugin offers, without a session ([7107f6c](https://github.com/cwrau/aoe-plugin-wakeup/commit/7107f6c3200cf4898e5bdc3fa9f0b8d64220cc34))
* ask the user through the host's plugin prompt instead of an approval queue ([c8df919](https://github.com/cwrau/aoe-plugin-wakeup/commit/c8df9198033f22052dd0d3f59cdf8cf7cf5ebfe1))
* badges link to the page, session-filtered, and the page gets a session filter field ([9634e0a](https://github.com/cwrau/aoe-plugin-wakeup/commit/9634e0a29a5c01cbb39fbd898e8414e4b4b1ef20))
* link every shown session to the session itself on the page and in the pane ([22c7cc0](https://github.com/cwrau/aoe-plugin-wakeup/commit/22c7cc056c9ccfd0a472ad0d9e0955574c08ab4a))
* merge the approvals and wakeups pages into one with a shared page state ([e0f6b51](https://github.com/cwrau/aoe-plugin-wakeup/commit/e0f6b518261f44b2ca3598621d44146db6619966))
* require plugin API 44, where the host's plugin prompt now lives ([d55818c](https://github.com/cwrau/aoe-plugin-wakeup/commit/d55818c80e6ac4080eb5be4fc13ff6e91b6b60f9))
* show the next wakeup time on the session row badge ([#6](https://github.com/cwrau/aoe-plugin-wakeup/issues/6)) ([1ed1236](https://github.com/cwrau/aoe-plugin-wakeup/commit/1ed1236f30245ad7c620293d92caf7ed9897a470))
* wakeups as an aoe plugin with MCP tools, approvals, row badges and facets ([f2dc906](https://github.com/cwrau/aoe-plugin-wakeup/commit/f2dc906d7cf3e3ca74db7184dc7a6078602878ed))


### Bug Fixes

* **deps:** update module golang.org/x/sys to v0.51.0 ([#2](https://github.com/cwrau/aoe-plugin-wakeup/issues/2)) ([86f87ca](https://github.com/cwrau/aoe-plugin-wakeup/commit/86f87ca07354aa3b121d474196305e1c14ed3ed8))
* keep only the newest 500 finished wakeups on disk ([82871b1](https://github.com/cwrau/aoe-plugin-wakeup/commit/82871b12a0155524e536684202f44fc314c4712c))
* recheck ownership on a session's own edit, cancel or fire ([b9d2521](https://github.com/cwrau/aoe-plugin-wakeup/commit/b9d25213b62a039e30c1db7c032f09984cb36c2f))
* require plugin API 50, where the host's plugin prompt now lives ([a812e84](https://github.com/cwrau/aoe-plugin-wakeup/commit/a812e847d82348a2b5e95a8a83f534ce1a3cef59))
* require plugin API 51, where the host's plugin prompt now lives ([bb87485](https://github.com/cwrau/aoe-plugin-wakeup/commit/bb87485e050db4beef6d3f1b4f37de00dad5ab64))
* require plugin API 52, where the host's plugin prompt now lives ([c6372d3](https://github.com/cwrau/aoe-plugin-wakeup/commit/c6372d32bd6dea3d74241eccf4d12ff14a8207b2))
* require plugin API 53, where the host's plugin prompt now lives ([a3d2bd9](https://github.com/cwrau/aoe-plugin-wakeup/commit/a3d2bd904d5000c0292089be4f7c1b7497384e4b))
* validate creator, editor and timestamps of imported legacy records ([14f78ee](https://github.com/cwrau/aoe-plugin-wakeup/commit/14f78ee9fb36d21ca8bf9f34eeb26c0b5d14b968))


### Miscellaneous Chores

* add license, ci checks, renovate and release-please ([a72b4e3](https://github.com/cwrau/aoe-plugin-wakeup/commit/a72b4e363b41a206e5de31fed143b2361f78b20e))
* **deps:** update googleapis/release-please-action digest to 27f1e90 ([#7](https://github.com/cwrau/aoe-plugin-wakeup/issues/7)) ([75a9171](https://github.com/cwrau/aoe-plugin-wakeup/commit/75a91715a1e5dc3e98dcceb2b873ed90d0f425c4))
* **deps:** update googleapis/release-please-action digest to 551209b ([#1](https://github.com/cwrau/aoe-plugin-wakeup/issues/1)) ([68ac870](https://github.com/cwrau/aoe-plugin-wakeup/commit/68ac870567814814ef616c440397987ea636f9fa))
* initial commit ([79217c3](https://github.com/cwrau/aoe-plugin-wakeup/commit/79217c38217f6e04e130a21f57fb888adb335cd5))
