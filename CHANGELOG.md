# Changelog

## VinuChain (Elemont series)

> Generated from the `vX.Y.Z-elemont` git tag history. Each entry lists the
> user- and operator-facing changes shipped in that release.

### Unreleased

- The node no longer searches `chaindata` for an interrupted prune when it starts. The search could make a start fail with `failed to recover pruning`, and on a large database a node could stay unable to start. It never found anything, as `prune-state` writes to `<datadir>/tmp`. After an interrupted `opera snapshot prune-state`, the node starts as before: run `prune-state` again to finish, before you use `opera db heal`.
- `db transform`, `db heal --experimental` and `export genesis` refuse a directory marked with `chaindata/unfinished`. `db transform` also refuses a custom database route that names a path, as it reads only the stores inside `chaindata`. Don't use it to move data off a path either: it doesn't see that store.
- A custom database route that names a path still works on a data directory that already holds chain data. The node warns about each such route at start: these stores aren't checked, and a missing or dirty one isn't detected, as before. If one is on another disk, make sure it is mounted, because the node otherwise creates empty stores there. A first start needs single directory names.
- Startup stops before migration if it finds `chaindata/unfinished` and preserves the data after a failed first start (#174). Check that no other node is running. Back up the whole data directory, including the keystore and validator keys. Do not remove the marker or start an older version there. Retry genesis or restore a snapshot with `--datadir` pointing to a new, empty directory. This does not transfer keys.
- On Linux, if `.vinuchain` contains a marker and partial or restored databases, a start without flags now stops there even when `.opera` exists. Preserve both directories. To continue using a verified legacy node, specify `--datadir "$HOME/.opera"`. A marker alone still leaves `.opera` as the default.

### v2.0.51-elemont — 2027-01-02

This release does not change consensus rules or the network protocol. Upgrade
one node at a time. Wait for it to sync and for its peers to reconnect before
upgrading the next one. Follow the release notes for restart and validator
precautions.

#### Node operators

- On mainnet, the node checks the upgrade history in the data directory at
  startup and refuses to start if it differs from mainnet. Keep the data
  directory and validator files intact. Check the error against the release
  notes and contact the maintainers before restoring a current snapshot.
  Never run a second node with the same validator key.
- A superseded genesis preset is refused for a fresh installation. Use a
  current chain data snapshot instead. For an existing chain database the
  old preset produces a warning, and the startup check still applies.
- `--tracenode=false` now disables trace recording. It previously enabled it.
  To keep recording, replace that flag with `--tracenode`. Without the flag,
  the configuration file decides.
- RPC calls, including payback queries, and the transaction pool report failed
  state reads. The pool retains transactions it could not check, including
  journaled transactions at startup, and retries them after the next block.
  Commands and normal node shutdown stop the pool before closing databases.
- `dumpconfig`, `export events` with gzip output and `export evm-keys` report
  failed writes or closes. The 10 MiB limit on local configuration files is
  gone. Help now shows the existing `--gcmode` default of `light`. The empty
  `/memsize/` debug page and unused Sentry log forwarding have been removed.

#### Transaction traces

- Replays retain saved traces and check replay results against the block
  before returning or saving them. An incomplete or inconsistent replay
  returns an error. Traces saved by older versions keep their original content.
- Replayed traces include `feeRefund`, calls to the staking contract and the
  network's own transactions at epoch end. Transaction positions account
  for earlier execution batches in the block. Failed calls and contract
  creations report their own errors. Calls from a constructor that later
  fails include the sender. Self-destructs show the contract balance.
- `trace_filter` handles block ranges and cancelled requests more reliably.
  A page that would return more than 10,000 matching traces now returns an
  error, even with `count`. Request a smaller range or page with `count` and
  `after`. **The `after` option now skips matching traces even without
  `count`.** Omit `after` or set it to zero to start at the first match.

#### Local networks and builds

- `opera network new` works with multiple validators. New `--fakenet` and
  `opera network new` chains with SfcV2 enabled start with the latest staking
  contract and have a different genesis hash. Fake validator keys from
  number 4 onward are now deterministic on Go 1.26 and may differ from
  earlier runs. These changes do not affect mainnet or testnet.
- Builds use Go 1.26.12. Dependency updates include `golang.org/x/net`
  v0.64.0, `klauspost/compress` v1.20.2 and updated transitive btcd
  dependencies.

### v2.0.50-elemont — 2026-12-31

- fix(txpool): keep the authorities of pooled set-code transactions in an index,
  and don't recover them while the pool is locked, except when transactions
  return to the pool after a reorg. After the first 1,000 authorizations of a
  message from a peer, the other transactions with authorizations wait in a
  queue, so that a flood of them can't block the node. The queue holds up to
  20 MiB, at most half of it from one peer. What doesn't fit is requested again
  if a peer has announced it.
- fix(rpc): offer the `admin` module only over IPC. HTTP and WebSocket drop it,
  with a warning if it is in their module list, so remote calls such as
  `admin_peers`, `admin_nodeInfo` and `admin_addPeer` stop working: use
  `opera attach` on the node's IPC socket. The `admin_startHTTP`,
  `admin_startRPC` and `admin_startWS` calls return an error: restart the node
  with `--http` or `--ws`. With `--ipcdisable`, only `opera console` and
  `opera js`, which start their own node, offer `admin`: restart the node
  without this flag to use `opera attach`.
- fix(rpc): on a node started with an HTTP or WebSocket server that offers
  `debug`, the calls that manage the process or the database return an error on
  all servers, IPC included: profiles, Go traces, log levels, garbage
  collection, `debug_memStats`, `debug_gcStats`, `debug_stacks` and
  `debug_chaindb*`. The `trace` module is not affected.
- fix(rpc): on a node started with an HTTP or WebSocket server,
  `personal_newAccount`, `personal_deriveAccount`, `personal_initializeWallet`
  and `personal_unpair` return an error on all servers, IPC included. Use `opera
  account new` for new accounts, and a node without these servers for the wallet
  calls. `personal_lockAccount` also returns an error, unless
  `--allow-insecure-unlock` is set.
- Stopping a server with `admin_stopHTTP` or `admin_stopWS` doesn't bring the
  refused calls back. For the `personal` calls, restart the node without
  `--http` and `--ws`. For the `debug` calls, it is enough to leave `debug` out
  of `--http.api` and `--ws.api`. If you use a config file, also change
  `HTTPHost`, `WSHost`, `HTTPModules` or `WSModules` there.
- This release is v2.0.49-elemont plus the changes above. It has no EVM,
  state-transition, chain-rule or protocol changes, so nodes can be updated one
  at a time. Other changes on the `elemont` branch since v2.0.49-elemont are not
  part of it.

### v2.0.49-elemont — 2026-08-24

- fix(deps): raise the audited go-ethereum advisory floor to v1.17.0 and use
  go-vinu v1.20.26-quota, which backports the applicable fixes without rebasing
  VinuChain onto a different EVM or consensus implementation.
- fix(p2p): bound unauthenticated snap response lists, nested trie-node request
  paths, and compact path sizes before typed decoding or trie expansion; retain
  the protocol's valid response slack and two-segment request shape.
- fix(crypto): reject short ECIES ciphertexts and invalid, non-canonical, or
  truncation-alias secp256k1 coordinates before decryption or scalar
  multiplication. Disconnect decoding and ping handling also use the bounded
  upstream security forms.
- test(txpool): make the pricing and eviction tests wait for the
  documented synchronous reorganization/event path, removing a full-suite
  timeout caused by asserting an explicitly asynchronous API.
- release: supersede v2.0.48-elemont for the 29 August mainnet upgrade so
  operators install this final binary once. There are no EVM, state-transition,
  receipt-encoding, chain-rule, activation-height, or protocol-capability
  changes relative to v2.0.48-elemont.

### v2.0.48-elemont — 2026-08-24

- fix(launcher): keep a populated legacy `.opera` data directory in use until
  `.vinuchain` independently carries chain state. Previously the mere existence
  of `.vinuchain` ended the fallback, so an empty directory left behind by a
  failed or interrupted start — or the `go-opera/`+`keystore/` shell that
  `opera account list` creates — silently moved the node onto empty state and
  resynced it from genesis. An interrupted empty database-directory skeleton
  is now also recovered as a first launch.
- fix(launcher): emit the legacy-data-directory notice through the node logger,
  once, and only when the default data directory is actually in use. It
  previously printed twice per invocation via the standard library logger, on
  every command including `opera version`, even when `--datadir` pointed
  somewhere else entirely.
- test(launcher): cover `DefaultDataDir` resolution across platforms and across
  the legacy-migration states, including the two regressions above.
- fix(ci): remove a superseded testnet-genesis constant that failed the lint
  gate.
- fix(deps): update to Go 1.25.13 and patched `x/net`/`x/text` releases for the
  current Go vulnerability gate.

### v2.0.47-elemont — 2026-08-21

- feat(payback): bake mainnet QuotaContractV2 and enable PaybackV2
- feat(sfc,rules): v2.0.47-elemont — SfcV2Patch10 (Cycle-165 lockup preservation) + mainnet full-parity staging
- fix(sfc): satisfy backfill scaffold lint
- fix(config): prove canonical testnet upgrade history
- fix(config): verify historical testnet upgrade seals
- fix(ci): repair Go and backfill lint gates
- fix(ops): persisted opera-swap script with trace-node safety guard (#10)

### v2.0.46-elemont — 2026-07-17

- chore(deps): pin Go 1.25.12 for GO-2026-5856

### v2.0.45-elemont — 2026-07-17

- fix(config): refuse datadirs that disagree with the testnet upgrade history
- feat(config): trusted preset for 2026-07-11 testnet genesis; refuse stale presets on fresh installs

### v2.0.44-elemont — 2026-07-09

- feat(sfc): SfcV2Patch9 — reward-cursor over-mint + repeated-reactivation fixes (Cycle-164)

### v2.0.43-elemont — 2026-07-08

- fix(sfc): SfcV2Patch8 heal floor honors owner-corrected deactivation epoch; v2.0.43-elemont

### v2.0.42-elemont — 2026-07-08

- feat(sfc): SfcV2Patch8 — full self-service reactivateValidator (Cycle-163)

### v2.0.41-elemont — 2026-06-21

- feat(sfc): SfcV2Patch7 — init reward cursor on delegate + testnet one-shot backfill

### v2.0.40-elemont — 2026-06-19

- chore(release): v2.0.40-elemont — bump go-vinu to v1.20.25-quota
- fix(lint,docs): canonical nolint directive; update FUZZING.md for native fuzzing
- fix(fuzz): anchor -fuzz regex; add block-records deep fuzz target (review)
- ci(changelog): add generator + release-tag CHANGELOG check
- ci(coverage): add a coverage regression gate (floor 34.5%)
- ci(lint): make golangci-lint a full-tree blocking gate
- fix(deps,ci): bump go to 1.25.11 (clears called stdlib CVEs), modernize actions
- fix(ci,gossip): grant lint PR-read, reclaim fuzz peer rate-limit buckets
- fix(docs): publish the fresh-install freeze before the upgrade window
- fix(ci,gossip): harden native fuzz harness, pin govulncheck, gate lint to PRs
- ci: add non-blocking coverage report
- ci: add golangci-lint (new-issues only)
- ci: add govulncheck supply-chain gate

### v2.0.39-elemont — 2026-06-11

- chore(release): v2.0.39-elemont — PaybackCache restart warm-up
- fix(payback): warm PaybackCache (epochs E-1 and E) on startup to fix mid-epoch restart consensus split (A1/T2)
- refactor(payback): drop dead address params; truthful CHANGELOG header
- ci: add GitHub Actions build/vet/test gate and remove dead appveyor.yml

### v2.0.38-elemont — 2026-06-04

- fix(evmwriter): suppress SFC balance warning noise

### v2.0.37-elemont — 2026-06-03

- chore(release): consume go-vinu precompile vector tests

### v2.0.36-elemont — 2026-06-03

- fix(evm): enforce VinuLatestEVM transaction gas cap

### v2.0.35-elemont — 2026-06-03

- chore(release): bump Elemont to 2.0.35

### v2.0.34-elemont — 2026-06-03

- feat(evm): add Vinu latest-EVM fork and eth_config

### v2.0.33-elemont — 2026-06-03

- feat(evm): stage Vinu BLS12-381 fork

### v2.0.32-elemont — 2026-06-03

- feat(config): stage full-parity mainnet upgrade flags + fix Quota proxy

### v2.0.31-elemont — 2026-05-29

- chore(release): bump Elemont version to 2.0.31
- refactor(gossip,ethapi): extract and pin unprotected-tx mainnet guard

### v2.0.30-elemont — 2026-05-28

- feat(ethapi): allowlist the canonical Arachnid deployer tx on mainnet

### v2.0.29-elemont — 2026-05-28

- feat(launcher): expose --rpc.allow-unprotected-txs CLI flag
- fix(ethapi): keep accepted Prague tx submission successful

### v2.0.28-elemont — 2026-05-19

- feat(evm): enable Prague set-code transactions

### v2.0.27-elemont — 2026-05-19

- chore(release): bump Elemont version to 2.0.27
- fix(evm): harden Elemont EIP activation

### v2.0.26-elemont — 2026-05-18

- fix(evm): close EIP audit gaps
- fix(evm): wire Shanghai transaction rules

### v2.0.24-elemont — 2026-05-18

- feat(evm): stage Cancun selfdestruct rules

### v2.0.23-elemont — 2026-05-18

- feat(evm): stage Cancun opcode support

### v2.0.22-elemont — 2026-05-18

- feat(evm): activate Shanghai on testnet

### v2.0.21-elemont — 2026-05-17

- fix(sfc): auto-backfill delegation rows on activation

### v2.0.20-elemont — 2026-05-17

- feat(sfc): wire SfcV2Patch6 backfill bytecode

### v2.0.19-elemont — 2026-05-16

- chore(release): bump Elemont version to 2.0.19
- fix(payback): rebind testnet PaybackV2 to corrected contract

### v2.0.18-elemont — 2026-05-15

- feat(payback,config): activate PaybackV2 on testnet
- fix(payback,config): apply PaybackV2 scaffold review fixes
- feat(payback,config): scaffold PaybackV2 upgrade flag
- fix(payback): correct quota upgrade event topic
- fix(testnet): use current public RPC in SFC helper

### v2.0.17-elemont — 2026-05-10

- fix(testnet): align payback proxy release target

### v2.0.16-elemont — 2026-05-10

- fix(payback): support receiver-funded quota stakes

### v2.0.15-elemont — 2026-05-06

- chore(release): v2.0.15-elemont
- fix(consensus+payback): preserve latest activation and tracked refunds
- fix(launcher): keep default bootnodes available for named VinuChain networks

### v2.0.14-elemont — 2026-05-02

- chore(release): v2.0.14-elemont
- refactor(utils): rename fast buffer Read/WriteByte to clear go vet warnings
- feat(consensus): activate SfcV2Patch5 + ElemontPubkeyValidation on testnet
- feat(sfc): install Cycle-161 SFC bytecode
- chore(release): v2.0.13-elemont
- feat(consensus): scaffold malformed-pubkey skip + SfcV2Patch5 Cycle-161 placeholder
- fix(rpc): compute gasUsedRatio from real block usage in eth_feeHistory
- fix(ops): add persisted opera-swap script with trace-node safety guard

### v2.0.12-elemont — 2026-04-25

- chore(release): v2.0.12-elemont — multi-SfcV2Patch divergence warn
- refactor(gossip): drop unused migration consts and launder typed nil
- feat(scripts): chaindata snapshot producer with SNAPSHOT_INFO.txt
- feat(gossip): warn on multi-SfcV2Patch co-activation at single seal

### v2.0.11-elemont — 2026-04-23

- chore(release): v2.0.11-elemont — SfcV2Patch4 Cycle-160 lock-end-time fix
- feat(sfc): inline real Cycle-160 bytecode for SfcV2Patch4
- fix(sfc): harden Patch4 bytecode validator with equality check and startup-time enforcement (#12)
- feat(sfc): add SfcV2Patch4 scaffolding + deadbeef placeholder guard

### v2.0.10-elemont — 2026-04-19

- chore(release): v2.0.10-elemont — SfcV2Patch3 reentrancy guard rollup
- feat(sfc): add SfcV2Patch3 flag for Cycle-159 bytecode re-flash

### v2.0.9-elemont — 2026-04-19

- chore(release): v2.0.9-elemont — trusted preset for regenerated testnet genesis
- feat(config): add trusted preset for 2026-04-19 testnet genesis with history

### v2.0.8-elemont — 2026-04-19

- chore(release): v2.0.8-elemont — PeerProgress drift caps hotfix
- fix(gossip): remove peer progress drift caps blocking stale-node rejoin

### v2.0.7-elemont — 2026-04-19

- chore(release): v2.0.7-elemont — per-peer quota sizing hotfix
- fix(gossip): size per-peer in-flight quota for full sync chunks

### v2.0.6-elemont — 2026-04-18

- feat(rpc): add vc_getPaybackBalance with concurrency cap

### v2.0.5-elemont — 2026-04-18

- feat(sfc): add SfcV2Patch2 flag to re-flash testnet SFC bytecode

### v2.0.4-elemont — 2026-04-17

- chore(release): v2.0.4-elemont — lachesis-base v0.1.6 rollup

### v2.0.3-elemont — 2026-04-17

- chore(release): v2.0.3-elemont — Cycle 152-158 audit hardening rollup
- fix(evm): clamp prevGasPowerLeft to maxGasPower in CalcValidatorGasPower
- fix(gossip): saturate DirtyGasRefund additions in gas price oracle backend
- fix(gossip): saturate GasRefund addition to prevent uint64 overflow in gas power check
- fix(evm): restore math.MaxUint64 gas pool for internal transactions in evmBlockWith
- fix(config): remove exported FakePassword constant from validatorpk public API
- refactor(evm): dedupe BaseFeeFloor construction and tighten EvmHeader consistency
- fix(payback): correct refundGas comment re: simulation guard behavior
- fix(sfc): correct reentrancyguard check for post-upgrade counter state
- refactor(evm): move baseFeeFloor from ApplyMessage param into BlockContext
- fix(payback): use chain-configured MinGasPrice as congestion threshold
- refactor(evm): cache base fee per block, eliminate per-tx bigint alloc
- fix(evm): enable dynamic EIP-1559 base fee with correct block gas limit
- fix(rpc): compute pending base fee from CalcBaseFee in tx pool
- fix(payback): suppress quota refunds when network is congested

### v2.0.2-elemont — 2026-04-11

- refactor(payback): hoist DB read out of pc.mu in getPaybackData
- fix(gossip): restore optimistic pre-check in createEvent

### v1.0.2-elemont — 2026-04-11

- feat(config): add SfcV2Patch flag to re-flash SFC V2 bytecode on activation
- fix(sfc): patch restakeRewards to isolate newly-stashed rewards before rescale

### v1.0.1-elemont — 2026-04-10

- fix(gossip): stage upgrade flags via DirtyRules so SFC V2 bytecode swap fires

### v1.0.0-elemont — 2026-04-07

- Initial elemont release.
- The effective default for `--gcmode` changed from `archive` to `light`.
  With the default configuration, a node no longer keeps every old state. Pass
  `--gcmode archive` if you need old states, for example for tracing or for
  balances at old blocks. It keeps the state of every block processed after you
  turn it on, but cannot bring back states that were already dropped.

---

## Upstream-inherited history (Fantom go-opera / Lachesis)

## v0.4.0 (October 14, 2018)

SECURITY:

* keygen: write keys to files instead of tty. 

FEATURES:

* proxy: Introduced in-memory proxy.
* cmd: Enable reading config from file (lachesis.toml, .json, or .yaml)

IMPROVEMENTS:

* node: major refactoring of configuration and initialization of Lachesis node.
* node: Node ID is calculated from public key rather than from sorting the 
peers.json file.

## v0.3.0 (September 4, 2018)

FEATURES:

* poset: Replaced Leemon Baird's original "Fair" ordering method with 
Lamport timestamps.
* poset: Introduced the concept of Frames and Roots to enable initializing a
poset from a "non-zero" state.
* node: Added FastSync protocol to enable nodes to catch up with other nodes 
without downloading the entire poset. 
* proxy: Introduce Snapshot/Restore functionality.

IMPROVEMENTS:

* poset: Refactored the consensus methods around the concept of Frames.
* poset: Removed special case for "initial" Events, and make use of Roots 
instead. 
* docs: Added sections on Lachesis and FastSync.
