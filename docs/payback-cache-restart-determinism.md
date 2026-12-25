# Payback cache: warm-up after a restart

The fee refund of a transaction depends on the payback quota that its sender has left. The
node tracks used quota and stakes in `PaybackCache` (`payback/payback_cache.go`), which exists
only in memory. The refund changes the sender's balance, and with it `block.Root`. So a node
that seals new blocks with an empty cache can split from its peers.

`Service.Start` therefore calls `WarmUpPaybackCache` (`gossip/c_block_callbacks.go`), after
`RecoverEVM` and before the node seals a new block. Versions before `v2.0.39-elemont` did not
do this (fixed in `a253958`).

`ReexecuteBlocks` uses its own cache and never writes to the live one, so refunds are not
counted twice.

## What is rebuilt

E is the current epoch.

| Map | Epochs in a running node | Epochs that affect refunds |
|---|---|---|
| `PaybackUsedMap` | E. It is emptied when a new epoch starts. | E |
| `StakesMap` | E, E-1 and E-2 | E and E-1 |

E-1 matters because `calculateFullDurationLocked` treats an address that staked in E but not in
E-1 differently from other addresses.

## How it works

1. Find the first block of epoch E-1. The state of epoch N is written when epoch N-1 is sealed,
   and its `LastBlock` is the last block of epoch N-1. So this block is
   `GetHistoryBlockEpochState(E-1).LastBlock.Idx + 1`.
2. If that state is missing (pruned or genesis-imported nodes), search back from the head with
   `FindBlockEpoch`. If no block belongs to E-1, start at block 1. A start inside epoch E would
   lose refunds, so the search never returns one.
3. For each block up to the head, call `PrepareForBlock`, `AddTransaction` for each transaction,
   and `FinishBlock`, with the epoch and rules from `GetHistoryEpochState(FindBlockEpoch(b))`.
   The block processor makes the same calls. `PrepareForBlock` empties `PaybackUsedMap` when the
   replay reaches epoch E.

Receipts come from `GetRawReceipts`. `evmstore.GetReceipts` would put its result in the receipts
cache that the RPC reads.

## Missing data

- **Receipts.** The node stops if a block has transactions but no matching receipts. The usual
  cause is `TxIndex=false`, because receipts are then never stored.
- **Blocks, epoch numbers and epoch states.** The node stops if one is missing after the first
  readable block. Blocks missing before it are skipped with a warning, because pruned and
  genesis-imported nodes don't have them.

## Rules for operators

- **Run validators with `TxIndex` on.** Turning it on later does not add receipts for old blocks.
  A node that ran without it must be synced again, from a snapshot or a genesis import, with
  `TxIndex` on.
- **Don't restart a validator in the two epochs after an upgrade that changes
  `QuotaCacheAddress`.** See the next section. If you must, restart from a state snapshot taken
  after those two epochs, or compare the node with a healthy peer before it emits events again.

## Known limit: a changed `QuotaCacheAddress`

A block that seals an epoch gets the new rules halfway (`sealEpochIfNeeded`, then `SetRules`).
The warm-up uses the old rules for the whole block. If the new rules change `QuotaCacheAddress`,
the block processor looks for later stakes in that block at the new address, but the warm-up
looks at the old one. `StakesMap` can then differ from a node that did not restart.

This affects at most one block per such upgrade. Replaying the block in two parts would mean
copying the sealing order into the warm-up, which is a bigger risk.

## Tests

- `payback/payback_restart_determinism_test.go`: the cache alone.
- `gossip/payback_restart_simulation_test.go`: real blocks and an emptied cache, for both maps.
- `gossip/payback_restart_recovery_test.go`: the order of the calls in the source code.
