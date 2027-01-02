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

### Transaction trace commands

Stop the node before working on its databases. Export a backup and check the
command's exit status and trace count before deleting any traces. Recreating
traces requires the historical state for those blocks.

```shell
$ opera --datadir /path/to/datadir export txtraces backup.gz 100 200
$ opera --datadir /path/to/datadir delete txtraces 100 200
$ opera --datadir /path/to/datadir import txtraces backup.gz
```

Both block numbers are inclusive. Deletion requires both. For export, omit
the last block to continue through the latest block or omit both to copy the
entire trace store, including imported traces unrelated to a block. A range
selects only transactions in those blocks, even if it spans the entire chain.
Block zero has no transactions. A later end is capped at the latest block.
Ranged exports and deletions skip missing blocks and report the count. They
skip absent traces, preserve empty values on export and stop on corrupt or
inconsistent references. If deletion fails, traces from earlier blocks and
some traces from the reported block may already be gone. Fix the error and
rerun the same range, or restore the backup. Import replaces traces with
matching transaction hashes, including earlier entries in the file.

Export to a new regular file, an existing named pipe or a device. Use a unique
filename. If the filesystem reports hard links as unsupported, a concurrent
writer can lose its file between the final check and rename. An interrupted
export may leave an incomplete `.partial` or `.partial.gz` file. If naming a
complete export fails, import it directly from the recovery path in the error.
A cleanup warning means both names refer to the same file. Remove the extra
name without editing it. A directory sync error or an unsupported sync warning
means the file is complete but its name may not survive a power loss. Verify
the backup before deleting traces. Pipes and devices receive output directly
and can contain incomplete data on failure.

Keep the input file unchanged during import. The 600 MiB limit applies to each
encoded record before compression. Trace export refuses larger records because
they cannot be imported. For traces and events, compare record counts with
the export. A plain file cut between records can look complete. A `.gz` suffix
enables gzip and detects a missing trailer. The `import events` count reports
records submitted for processing. The node may reject duplicates or invalid
events, or keep events buffered. The count cannot confirm how many it stored.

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
