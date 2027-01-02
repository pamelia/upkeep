# Changelog

## [1.13.1](https://github.com/pamelia/upkeep/compare/v1.13.0...v1.13.1) (2027-01-01)


### Bug Fixes

* **automation:** refresh hashed Python pins in the base worker ([3cd67fd](https://github.com/pamelia/upkeep/commit/3cd67fdcd92ce078009fa82fbd543962e77b3a5c))
* **automation:** sync direct Python pins with hashed requirements ([6aaa9c8](https://github.com/pamelia/upkeep/commit/6aaa9c833ae0f0f7eff1b9a7ffec3e7507415c12))

## [1.13.0](https://github.com/pamelia/upkeep/compare/v1.12.0...v1.13.0) (2026-12-20)


### Features

* **automation:** support proposal-only targets in independent queues ([#44](https://github.com/pamelia/upkeep/issues/44)) ([b8ebbdc](https://github.com/pamelia/upkeep/commit/b8ebbdc1a4e518be745c40ff735232a638c5d1aa))

## [1.12.0](https://github.com/pamelia/upkeep/compare/v1.11.0...v1.12.0) (2026-12-18)


### Features

* **verification:** verify deployments and releases before subsequent merges ([bc62ea1](https://github.com/pamelia/upkeep/commit/bc62ea1e634fc9386b983862f49545581c66b4ff))

## [1.11.0](https://github.com/pamelia/upkeep/compare/v1.10.0...v1.11.0) (2026-12-18)


### Features

* **security:** enforce release age, digest pins and npm registry signatures ([e7e5ea6](https://github.com/pamelia/upkeep/commit/e7e5ea6f90533bbbffad2cf4f8c753e48606906e))

## [1.10.0](https://github.com/pamelia/upkeep/compare/v1.9.0...v1.10.0) (2026-12-18)


### Features

* **automation:** split failing dependency batches and resolve compatible updates ([62800ff](https://github.com/pamelia/upkeep/commit/62800ffba58b97b0fb3fb4b77b053486925c0b61))

## [1.9.0](https://github.com/pamelia/upkeep/compare/v1.8.0...v1.9.0) (2026-12-18)


### Features

* **automation:** support Python, Terraform, Compose, Helm, pnpm, Yarn, Nix and CUE ([cb69ee7](https://github.com/pamelia/upkeep/commit/cb69ee7457d591174e0e3d76e9f26c6f8d0c1853))

## [1.8.0](https://github.com/pamelia/upkeep/compare/v1.7.0...v1.8.0) (2026-12-18)


### Features

* **automation:** run GitHub dependency updates without Flux ([95072c3](https://github.com/pamelia/upkeep/commit/95072c39f13d6eabdb998c4f03f91190ec1bec82))

## [1.7.0](https://github.com/pamelia/upkeep/compare/v1.6.0...v1.7.0) (2026-12-17)


### Features

* **automation:** verify image updates for mapped CronJobs ([20077bc](https://github.com/pamelia/upkeep/commit/20077bc82ce65d72dccc53b65ef403cfdb4a1187))


### Bug Fixes

* **automation:** keep generated management bundles out of the promotion queue ([7449e92](https://github.com/pamelia/upkeep/commit/7449e9218c99f9333d461482b9b5b7858e8dc41f))

## [1.6.0](https://github.com/pamelia/upkeep/compare/v1.5.0...v1.6.0) (2026-12-17)


### Features

* **automation:** propose dependency updates on discovery ([05c0fbd](https://github.com/pamelia/upkeep/commit/05c0fbd9ef01759c9f89e40101d3a1a0e4e79aa0))

## [1.5.0](https://github.com/pamelia/upkeep/compare/v1.4.0...v1.5.0) (2026-12-16)


### Features

* **automation:** log continuous scheduler and preflight activity ([29b6edb](https://github.com/pamelia/upkeep/commit/29b6edb8d5cd6c81f568bc0c04a508010556f6da))

## [1.4.0](https://github.com/pamelia/upkeep/compare/v1.3.0...v1.4.0) (2026-12-16)


### Features

* **automation:** run affected cuenv checks before publishing proposals ([716e72f](https://github.com/pamelia/upkeep/commit/716e72fda51a11b7f033c09c04f381ca21c7e37c))


### Bug Fixes

* **automation:** verify cuenv 0.91.0 runner dependency metadata ([74a8b1f](https://github.com/pamelia/upkeep/commit/74a8b1fa1f159817fc12147414369b8b4fdb21c2))

## [1.3.0](https://github.com/pamelia/upkeep/compare/v1.2.0...v1.3.0) (2026-12-16)


### Features

* **automation:** check Go proposals and avoid repeating failed CI ([22545a6](https://github.com/pamelia/upkeep/commit/22545a62d2f59908a6cf86a8b39e0ecc6b9245bd))
* **automation:** support configurable dependency batches ([2116894](https://github.com/pamelia/upkeep/commit/2116894b6b99230c096d1d971cbaec6aaee08ce3))

## [1.2.0](https://github.com/pamelia/upkeep/compare/v1.1.1...v1.2.0) (2026-12-15)


### Features

* **automation:** maintain open proposals between scans ([95f27db](https://github.com/pamelia/upkeep/commit/95f27dbdf9d29ae08e91815e07df4e7a840ea359))
* **automation:** run continuous upgrades with persistent dependency checks ([9a9323b](https://github.com/pamelia/upkeep/commit/9a9323b48cd5cf3539b7242eaaa2a681ea66c874))

## [1.1.1](https://github.com/pamelia/upkeep/compare/v1.1.0...v1.1.1) (2026-12-14)


### Bug Fixes

* **automation:** check proposals against the live target branch ([0d5ae88](https://github.com/pamelia/upkeep/commit/0d5ae88c69c5d9a467c6236dd7b052967e1063db))

## [1.1.0](https://github.com/pamelia/upkeep/compare/v1.0.1...v1.1.0) (2026-12-14)


### Features

* **automation:** verify image rollouts and signed dependency repairs ([594c234](https://github.com/pamelia/upkeep/commit/594c2340230c1408147031b783e47b42ecc12a7c))

## [1.0.1](https://github.com/pamelia/upkeep/compare/v1.0.0...v1.0.1) (2026-12-14)


### Bug Fixes

* **automation:** prevent jq from racing Renovate during startup ([7b46c37](https://github.com/pamelia/upkeep/commit/7b46c373013fb835c1d47b9efd2132be96ef9e89))

## 1.0.0 (2026-12-13)


### Features

* **automation:** coordinate guarded dependency pull requests and Flux rollouts ([#3](https://github.com/pamelia/upkeep/issues/3)) ([92715eb](https://github.com/pamelia/upkeep/commit/92715ebbc262976a27872a53b1dd7bb76185ed39))
* **automation:** preview grouped upgrades and gate dependency changes on CI ([5019f57](https://github.com/pamelia/upkeep/commit/5019f5735c0e78d161dc6ff722a3253ca623131b))
* **automation:** repair failed Go dependency proposals and prepare v1 ([f113188](https://github.com/pamelia/upkeep/commit/f113188404ec4ec8c8f7042954c45db2b9dd2b73))
* **discovery:** inventory dependencies from a Git revision ([842c106](https://github.com/pamelia/upkeep/commit/842c106fec00db091d0c1ad43aaf655880c3f780))
* **discovery:** schedule read-only release checks from Flux sources ([#2](https://github.com/pamelia/upkeep/issues/2)) ([2e77d04](https://github.com/pamelia/upkeep/commit/2e77d040a0cc99ec125e36dd52d187d164d3adb9))


### Bug Fixes

* **automation:** generate npm lockfiles for dependency proposals ([#6](https://github.com/pamelia/upkeep/issues/6)) ([4a5196b](https://github.com/pamelia/upkeep/commit/4a5196b84845397ec493ff1cdc5891a6b1206940))
* **automation:** unblock proposals with limited App permissions and undated Go releases ([#4](https://github.com/pamelia/upkeep/issues/4)) ([53acd79](https://github.com/pamelia/upkeep/commit/53acd79be097235293bcc5c3a603c45d98125830))
* **register:** validate the App manifest and scope Renovate issue access ([#5](https://github.com/pamelia/upkeep/issues/5)) ([513f1e8](https://github.com/pamelia/upkeep/commit/513f1e8a8c47d8cdbe1ae618228b9f994ab2c09a))
