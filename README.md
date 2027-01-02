# VinuChain

EVM-compatible blockchain secured by the Lachesis asynchronous DAG-based BFT consensus algorithm. Forked from [Fantom's go-opera](https://github.com/Fantom-foundation/go-opera) with VinuChain-specific features including a fee refund (payback) system, SFC V2 staking contract, and extensive security hardening.

## Networks

| Network | ID | Hex |
|---------|----|-----|
| Mainnet | 207 | `0xcf` |
| Testnet | 206 | `0xce` |
| Fakenet | 27 | `0x1b` |

## Architecture

VinuChain is built on three repositories:

| Repository | Purpose |
|------------|---------|
| [VinuChain](https://github.com/VinuChain/VinuChain) | Node binary: consensus integration, block processing, gossip, RPC, payback system |
| [go-vinu](https://github.com/VinuChain/go-vinu) | Forked go-ethereum: EVM execution, P2P, accounts, FeeRefund receipt field |
| [lachesis-base](https://github.com/VinuChain/lachesis-base) | Forked Lachesis consensus: DAG-BFT, event processing, stream hardening |

Key packages in this repository:

| Package | Purpose |
|---------|---------|
| `gossip/` | Main node service: P2P, event/block processing, tx pool, emitter |
| `evmcore/` | EVM state transitions and block execution |
| `opera/` | Chain rules, network configs, upgrade flags, on-chain contract bindings |
| `payback/` | Fee refund cache: per-address refunds based on staking activity |
| `inter/` | Core data types: events, blocks, timestamps |
| `vecmt/` | Vector clocks for DAG consensus (median time, cheater detection) |
| `integration/` | Genesis creation and store wiring |

### Upgrade system

Hard forks are gated by boolean flags in `opera.Upgrades`. Each flag enables consensus-critical behavior changes and is activated by shipping a new binary with the flag set in the network's hardcoded rule constructor.

| Flag | What it enables |
|------|----------------|
| `Berlin` | EIP-2565, EIP-2929, EIP-2718, EIP-2930 |
| `London` | EIP-1559 base fee, EIP-3529 |
| `Shanghai` | Warm coinbase, `PUSH0`, initcode size limit and gas cost |
| `Cancun` | Transient storage (`TLOAD`/`TSTORE`), `MCOPY` and the EIP-6780 `SELFDESTRUCT` limits, without blob transactions |
| `Prague` | EIP-7702 set-code transactions |
| `VinuBLS12381` | EIP-2537 BLS12-381 precompiles |
| `VinuLatestEVM` | `P256VERIFY`, `CLZ`, new `MODEXP` limits and prices, EIP-7825 gas cap per transaction |
| `Llr` | Lightweight Lachesis revision |
| `Podgorica` | Fee refund / payback system |
| `SfcV2` | SFC V2 contract upgrade, 30% base fee burn |
| `Elemont` | Consensus fixes: NoCheaters merged view, epoch boundary hardening |
| `ElemontPubkeyValidation` | Rejects validators with a malformed public key at the epoch seal |
| `PaybackV2` | Moves the fee refund system to the second quota contract |

Mainnet and testnet have all of these. Testnet also has `SfcV2Patch` to `SfcV2Patch10` and `PaybackV2Patch`, which corrected contracts that were already live there.

## Building the source

Requires Go 1.26.12+ and a C compiler.

```shell
make opera
```

The build output is `build/opera`.

## Running `opera`

### Launching a network

On Linux, if both `~/.opera` and `~/.vinuchain` exist, the default stays
with `~/.opera` when the new directory contains no chain data, even if it
has a bare `chaindata/unfinished` marker. If the new directory also contains
database files, the default is `~/.vinuchain`. This choice also affects
account and validator commands that use the default keystore.

For a custom database layout, use a single directory name within each
backend. Startup checks the configured routes and follows backend directory
links for inspection. If a directory cannot be read, check its path, mount
and permissions before retrying.

Earlier releases also accepted a path, `.`, `..` or no name at all as a database
name. A data directory that already holds chain data keeps working with such a
route, and the node warns about it. These stores, and store directories that are
symbolic links, aren't checked: a missing or dirty one isn't detected, as in
earlier releases. If one is on another disk, make sure it is mounted before you
start the node or run any database command, because empty stores are otherwise
created there. The node refuses to start if the `gossip` store on a path is
missing or empty. `db heal --experimental` changes these stores like the others
(it rolls `gossip` back and erases `lachesis` and the current epoch stores), but
doesn't check or clear their dirty mark. Back them up first.

A first start needs single directory names. `db transform` refuses a
configuration with such a route, and a store that is a symbolic link, as it reads
only the stores inside `chaindata`. For the same reason, don't use it to move
data off a path: it doesn't see that store. `db compact` doesn't compact these
stores either.

`export genesis` and `snapshot prune-state` remove the data directory's `tmp`.
They refuse to run while it holds databases that an interrupted `db transform`
left there.

If you find an `unfinished` marker, stop the nodes and back up both directories,
including keystores and validator keys. Startup and database maintenance refuse
the marked directory. Leave it intact and never run an older binary on it.
If you have verified the old node, select it explicitly with
`opera --datadir "$HOME/.opera"`. Use a new, empty datadir to retry genesis
or restore a snapshot.

To join mainnet or testnet, restore a chain data snapshot first: see [Bootstrap the Chain Data](https://vinu.gitbook.io/vinuchain/technical-docs/nodes-and-validators/read-only-node#bootstrap-the-chain-data). Don't use a genesis file from before the network upgrades: a node started from one can't follow the network.

Then launch a read-only (non-validator) node on the restored data:

```shell
$ opera --datadir /path/to/datadir
```

If a mainnet node missed the August 2026 upgrade, follow the [snapshot recovery guide](https://vinu.gitbook.io/vinuchain/technical-docs/vinuchain-mainnet/snapshot-recovery).

### Configuration

```shell
$ opera --config /path/to/your_config.toml
```

Export your current configuration:

```shell
$ opera --your-favourite-flags dumpconfig
```

`--tracenode` enables transaction trace recording. `--tracenode=false` disables it, even if `[OperaStore]` sets `TraceTransactions = true`. Earlier versions enabled recording whenever the flag was present.

### Node management calls

The `admin` module is only available over IPC, not over HTTP or WebSocket:

```shell
$ opera attach /path/to/datadir/opera.ipc
```

With `--ipcdisable`, only `opera console` and `opera js`, which start their own node, offer it.

A node that was started with `--http` or `--ws` refuses calls that manage accounts, such as
`personal_newAccount`, on all its servers, IPC included. If one of these servers offers `debug`,
the node also refuses the `debug` calls that manage the process or the database. For the `personal`
calls, restart the node without `--http` and `--ws`. For the `debug` calls, it is enough to leave
`debug` out of `--http.api` and `--ws.api`. If you use a config file, also change `HTTPHost`, `WSHost`,
`HTTPModules` or `WSModules` there. Use `opera account new` to create an account.

### Validator

Create a new validator private key:

```shell
$ opera validator new
```

Launch a validator:

```shell
$ opera --nousb --validator.id YOUR_ID --validator.pubkey 0xYOUR_PUBKEY
```

`opera` will prompt for a password to decrypt the validator private key. Optionally, specify a password file with `--validator.password`.

### Participation in discovery

Specify your public IP for better connectivity. Ensure TCP/UDP p2p port (5050 by default) is open.

```shell
$ opera --nat extip:1.2.3.4
```

## Dev

### Running testnet

The restored snapshot decides which network the node joins. Use a separate datadir for testnet to avoid collisions:

```shell
$ opera --datadir /path/to/datadir
$ opera --datadir /path/to/datadir account new
$ opera --datadir /path/to/datadir attach
```

### Testing

```shell
make test               # run all tests
go test ./...           # equivalent
go test -race ./...     # with race detector
make coverage           # coverage report
```

### Fakenet (private testing)

Fakenet generates a genesis with N validators with equal stakes. Validator private keys are deterministic — use only for testing.

Single validator (PoA-like):

```shell
$ opera --fakenet 1/1
```

Five validators (run per validator):

```shell
$ opera --fakenet 1/5   # first validator
$ opera --fakenet 2/5   # second validator
```

Non-validator node:

```shell
$ opera --fakenet 0/5
```

Connect nodes via bootnode:

```shell
$ opera --fakenet 1/5 --bootnodes "enode://verylonghex@1.2.3.4:5050"
```

### Demo

```shell
cd demo/
./start.sh    # start VinuChain processes
./stop.sh     # stop
./clean.sh    # erase chain data
```

### Go API changes

`gossip.PaybackStore` and `gossip.NewPaybackStore` are gone. Pass a `*gossip.Store` wherever a `payback.Store` is needed. If you have your own implementation of `payback.Store`:

- Rename `GetCurrentEpoch() idx.Epoch` to `GetEpoch() idx.Epoch`.
- Return `idx.Block` instead of `uint64` from `GetLatestBlockIndex()`.

## License

GNU Lesser General Public License v3.0 — see [COPYING.LESSER](COPYING.LESSER) and [COPYING](COPYING).
