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

The warm-up rebuilds the epochs in the last column. No refund reads the stakes of E-2. The cache is
rebuilt and not saved to disk, because saving it would change the database format.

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
   The block processor fills the cache with the same methods, so a new write to the cache there
   must be added here too. `PrepareForBlock` empties `PaybackUsedMap` when the replay reaches
   epoch E.

Receipts come from `GetRawReceipts`. `evmstore.GetReceipts` would also fill the receipts cache that
the RPC reads, and a call with an empty block hash would leave receipts with a wrong `blockHash`
there. It also stops the node with an unclear error if receipts are missing.

## Missing data

- **Receipts.** The node stops if a block has transactions but no matching receipts. Possible
  causes: the node ran with `TxIndex=false`, so the block processor did not store them;
  `opera snapshot prune-receipts` deleted them; or the database is damaged.
- **Blocks, epoch numbers and epoch states.** The first readable block is the first one that has all
  three. The node stops if one is missing after it. Blocks before it are skipped with a warning,
  because genesis-imported and pruned nodes can lack old data. If no block is readable, the node
  starts with an empty cache.

## Rules for operators

- **Run every node with `TxIndex` on (the default), not only validators.** A node that ran without
  it will almost always stop at its next restart, because every block that seals an epoch has
  transactions. Turning it on later does not add receipts for old blocks. The node must be synced
  again, from a snapshot or a genesis import, with `TxIndex` on.
- **Don't restart a validator in the two epochs after an upgrade that changes `QuotaCacheAddress`
  (so far PaybackV2 and PaybackV2Patch).** See the next section. If you must, restart from a state
  snapshot taken after those two epochs, or compare the node with a healthy peer before it emits
  events again.

## Known limit: a changed `QuotaCacheAddress`

`PaybackV2` and `PaybackV2Patch` change `QuotaCacheAddress` inside the block that seals an epoch
(`sealEpochIfNeeded` calls `SetRules`). All user transactions in that block run after the change,
so the block processor looks for their stakes at the new address. The warm-up uses the old rules
for the whole block, so it looks at the old address. `StakesMap` can then differ from a node that
did not restart.

This affects at most one block per such upgrade. Replaying the block in two parts would mean
copying the sealing order into the warm-up, which is a bigger risk.

## Tests

- `payback/payback_restart_determinism_test.go`: the cache alone.
- `gossip/payback_restart_simulation_test.go`: real blocks and an emptied cache, for both maps.
- `gossip/payback_restart_recovery_test.go`: reads the source code and checks which calls are made,
  on which cache, and in which order.
