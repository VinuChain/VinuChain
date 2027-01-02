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

### Changing the database layout

Stop the node and any other commands using the databases. Back up the entire data directory
and leave room on the `chaindata` filesystem for a second copy. For example, to switch to
`pbl-1`, run

```shell
$ opera --datadir /path/to/datadir --db.preset pbl-1 db transform
```

Keep the same preset when starting the node. If the transform stops, keep
`chaindata/transform` and rerun the same command. If `chaindata/transform/plan.json` exists,
the command finishes that plan and exits. The node and other database commands refuse
to open the databases while the plan exists.

If the plan is gone but the command could not confirm its removal, the new layout is
in place. Startup is possible. Rerun the same command with the same preset before
starting the node so that the command can finish cleanup safely. If a saved plan
disagrees with the databases, preserve the entire data directory and ask a maintainer
to check it.

If the command reports an existing `transform-probe`, preserve that entry. A stopped
run can leave an empty probe in a database or its parent. Check the path and its
contents before moving it aside, then retry with the same preset. Do not remove
files from the saved plan or its copies.

The node and database commands share the empty file `chaindata/.opera.lock`. Leave it
in place, including when using a link to another drive. An interrupted first start
will not clear a linked `chaindata`. Check the target and back it up before restarting
through its real directory. The snapshot script also expects real directories so
it can archive the data and check for a pending transform.

On a failed first start, cleanup keeps the database type directories in place so
they can remain mounted. Leave `chaindata/unfinished` in place if cleanup stops.
The next start uses it to retry cleanup before applying genesis.

If an older version left databases in `tmp`, preserve both `tmp` and `chaindata`. Either may
contain the only complete copy of a database. Back up both and ask a maintainer for help
before moving or deleting anything.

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

## License

GNU Lesser General Public License v3.0 — see [COPYING.LESSER](COPYING.LESSER) and [COPYING](COPYING).
