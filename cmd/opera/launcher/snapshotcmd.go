// Copyright 2020 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore"
	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/go-opera/inter"
)

var (
	PruneExactCommand = cli.BoolFlag{
		Name:  "prune.exact",
		Usage: `full pruning without usage of bloom filter (false by default)`,
	}
	PruneGenesisCommand = cli.BoolTFlag{
		Name:  "prune.genesis",
		Usage: `prune genesis state (true by default)`,
	}
	PruneKeepEpochsFlag = cli.IntFlag{
		Name:  "prune.keepepochs",
		Usage: "number of finalized epochs to retain beyond the current epoch",
		Value: 2,
	}
	PruneKeepBlocksFlag = cli.IntFlag{
		Name:  "prune.keepblocks",
		Usage: "number of recent blocks whose receipts and tx data are retained",
		Value: 2628000,
	}
	snapshotCommand = cli.Command{
		Name:        "snapshot",
		Usage:       "A set of commands based on the snapshot",
		Category:    "MISCELLANEOUS COMMANDS",
		Description: "",
		Subcommands: []cli.Command{
			{
				Name:      "prune-state",
				Usage:     "Prune stale EVM state data based on the snapshot",
				ArgsUsage: "[--prune.exact] [--prune.genesis=false] [<state-root>]",
				Action:    utils.MigrateFlags(pruneState),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					PruneExactCommand,
					PruneGenesisCommand,
					DataDirFlag,
					utils.AncientFlag,
					utils.RopstenFlag,
					utils.RinkebyFlag,
					utils.GoerliFlag,
					utils.CacheTrieJournalFlag,
					utils.BloomFilterSizeFlag,
				},
				Description: `
opera snapshot prune-state [--prune.exact] [--prune.genesis=false] [<state-root>]
will prune historical state data with the help of the state snapshot.
All trie nodes and contract codes that do not belong to the head state will be
deleted from the database. The head state is the only possible target: another
<state-root> is refused. With --prune.genesis=false the genesis state stays too.

If this is interrupted or fails, run it again with the same options before you
start the node. Without --prune.genesis=false it permanently deletes the genesis
state, also if the earlier run was meant to keep it.
If it then says that the databases are dirty, do not run "opera db heal", which
can choose a partly deleted state: leave the node stopped and ask the VinuChain
team. If it says "head doesn't match snapshot", that the snapshot is not old
enough, or that the head state is not in the database, nothing was deleted: start
the node, wait until it has generated the snapshot, stop it and run prune-state
again.
If the run stopped while compacting, "opera db compact" frees the space.

With --prune.genesis=false the command stops without deleting anything if a part
of the genesis state is missing or can't be read. Running it without that flag
then permanently deletes what is left of the genesis state.

WARNING: It's necessary to delete the trie clean cache after the pruning.
If you set TrieCleanJournal in the config file, delete that path yourself after
pruning. opera does not delete it. The --cache.trie.journal option has no
effect.
`,
			},
			{
				Name:      "verify-state",
				Usage:     "Recalculate state hash based on the snapshot for verification",
				ArgsUsage: "<root>",
				Action:    utils.MigrateFlags(verifyState),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					DataDirFlag,
					utils.AncientFlag,
					utils.RopstenFlag,
					utils.RinkebyFlag,
					utils.GoerliFlag,
				},
				Description: `
geth snapshot verify-state <state-root>
will traverse the whole accounts and storages set based on the specified
snapshot and recalculate the root hash of state for verification.
In other words, this command does the snapshot to trie conversion.
`,
			},
			{
				Name:      "traverse-state",
				Usage:     "Traverse the EVM state with given root hash for verification",
				ArgsUsage: "<root>",
				Action:    utils.MigrateFlags(traverseState),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					DataDirFlag,
					utils.AncientFlag,
					utils.RopstenFlag,
					utils.RinkebyFlag,
					utils.GoerliFlag,
				},
				Description: `
geth snapshot traverse-state <state-root>
will traverse the whole state from the given state root and will abort if any
referenced trie node or contract code is missing. This command can be used for
state integrity verification. The default checking target is the HEAD state.

It's also usable without snapshot enabled.
`,
			},
			{
				Name:      "traverse-rawstate",
				Usage:     "Traverse the EVM state with given root hash for verification",
				ArgsUsage: "<root>",
				Action:    utils.MigrateFlags(traverseRawState),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					DataDirFlag,
					utils.AncientFlag,
					utils.RopstenFlag,
					utils.RinkebyFlag,
					utils.GoerliFlag,
				},
				Description: `
geth snapshot traverse-rawstate <state-root>
will traverse the whole state from the given root and will abort if any referenced
trie node or contract code is missing. This command can be used for state integrity
verification. The default checking target is the HEAD state. It's basically identical
to traverse-state, but the check granularity is smaller.

It's also usable without snapshot enabled.
`,
			},
			{
				Name:      "prune-gossip",
				Usage:     "Prune old gossip epoch data (events, votes, epoch state history)",
				ArgsUsage: "[--prune.keepepochs=2]",
				Action:    utils.MigrateFlags(pruneGossip),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					PruneKeepEpochsFlag,
					DataDirFlag,
				},
				Description: `
opera snapshot prune-gossip
deletes gossip-layer data (events, LLR votes, epoch state history) for all epochs
older than currentEpoch - keepEpochs - 1. After pruning, historical event and log
queries for those epochs will no longer be available.
`,
			},
			{
				Name:      "prune-receipts",
				Usage:     "Prune old EVM receipts and transaction data",
				ArgsUsage: "[--prune.keepblocks=2628000]",
				Action:    utils.MigrateFlags(pruneReceipts),
				Category:  "MISCELLANEOUS COMMANDS",
				Flags: []cli.Flag{
					PruneKeepBlocksFlag,
					DataDirFlag,
				},
				Description: `
opera snapshot prune-receipts
deletes EVM receipt data, tx positions, and internal tx records for blocks older
than latestBlock - keepBlocks. After pruning, eth_getTransactionReceipt and
eth_getTransaction will fail for the pruned block range.
`,
			},
		},
	}
)

// genesisRootToKeep returns the root of the genesis state, for --prune.genesis=false.
func genesisRootToKeep(index *idx.Block, getBlock func(idx.Block) *inter.Block) (common.Hash, error) {
	if index != nil {
		if block := getBlock(*index); block != nil && block.Root != (hash.Hash{}) {
			return common.Hash(block.Root), nil
		}
	}
	return common.Hash{}, fmt.Errorf("%w (there is no record of the genesis block)", evmpruner.ErrGenesisIncomplete)
}

func pruneState(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	// The error for dirty databases names "db heal", which is wrong after an
	// interrupted prune.
	if err := integration.CheckStateInitialized(path.Join(cfg.Node.DataDir, "chaindata"), cfg.DBs); err != nil {
		log.Error("If the databases are dirty after an interrupted prune-state, do not run \"opera db heal\", " +
			"which can choose a partly deleted state. Leave the node stopped and ask the VinuChain team")
		return err
	}
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	if gdb.GetGenesisID() == nil {
		return errors.New("failed to open snapshot tree: genesis is not written")
	}

	// Without a record of the genesis block, stop before any file is touched.
	genesisRoot := common.Hash{}
	if !ctx.BoolT(PruneGenesisCommand.Name) {
		var err error
		genesisRoot, err = genesisRootToKeep(gdb.GetGenesisBlockIndex(), gdb.GetBlock)
		if err != nil {
			return err
		}
		// If this state is missing, Prune stops before it deletes anything.
		log.Info("Excluding genesis state from pruning", "root", genesisRoot)
	}

	tmpDir := path.Join(cfg.Node.DataDir, "tmp")
	if err := evmpruner.RemoveUnfinished(tmpDir); err != nil {
		return fmt.Errorf("failed to remove the files of an interrupted prune: %w", err)
	}
	root := common.Hash(gdb.GetBlockState().FinalizedStateRoot)
	var bloom evmpruner.StateBloom
	var err error
	if ctx.Bool(PruneExactCommand.Name) {
		log.Info("Initializing LevelDB storage of in-use-keys")
		// Other commands use the folder too, so remove only what this run makes.
		setDir := path.Join(tmpDir, evmpruner.ExactSetName)
		if _, err := os.Lstat(setDir); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s was not made by prune-state, move it away", setDir)
		}
		if _, err := os.Lstat(tmpDir); errors.Is(err, os.ErrNotExist) {
			defer func() { _ = os.Remove(tmpDir) }() // only if it is empty
		}
		if err := os.MkdirAll(tmpDir, 0700); err != nil {
			return err
		}
		defer func() {
			if err := evmpruner.RemoveUnfinished(tmpDir); err != nil {
				log.Warn("Failed to remove the temporary files of the prune", "err", err)
			}
		}()
		lset, closer, err := evmpruner.NewLevelDBSet(setDir)
		if err != nil {
			log.Error("Failed to create state bloom", "err", err)
			return err
		}
		bloom = lset
		defer func() { _ = closer.Close() }()
	} else {
		size := ctx.Uint64(utils.BloomFilterSizeFlag.Name)
		log.Info("Initializing bloom filter of in-use-keys", "size (MB)", size)
		bloom, err = evmpruner.NewProbabilisticSet(size)
		if err != nil {
			log.Error("Failed to create state bloom", "err", err)
			return err
		}
	}
	pruner, err := evmpruner.NewPruner(gdb.EvmStore().EvmDb, genesisRoot, root, bloom)
	if err != nil {
		log.Error("Failed to open snapshot tree", "err", err)
		return err
	}
	if ctx.NArg() > 1 {
		log.Error("Too many arguments given")
		return errors.New("too many arguments")
	}
	var targetRoot common.Hash
	if ctx.NArg() == 1 {
		targetRoot, err = parseRoot(ctx.Args()[0])
		if err != nil {
			log.Error("Failed to resolve state root", "err", err)
			return err
		}
	}
	if err = pruner.Prune(targetRoot); err != nil {
		log.Error("Failed to prune state", "err", err)
		switch {
		case errors.Is(err, evmpruner.ErrPartlyPruned):
			log.Error("Run prune-state again with the same options before you start the node. " +
				"Without --prune.genesis=false it permanently deletes the genesis state")
		case errors.Is(err, evmpruner.ErrGenesisIncomplete), errors.Is(err, evmpruner.ErrKeysNotRecorded):
			// The error says what to do.
		default:
			log.Error("Nothing was deleted. If the head state is not in the database or the snapshot is not " +
				"ready, start the node, wait until it has generated the snapshot, stop it and run prune-state again")
		}
		return err
	}
	return nil
}

func verifyState(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	genesis := gdb.GetGenesisID()
	if genesis == nil {
		return errors.New("failed to open snapshot tree: genesis is not written")
	}

	evmStore := gdb.EvmStore()
	root := common.Hash(gdb.GetBlockState().FinalizedStateRoot)

	err := evmStore.GenerateEvmSnapshot(root, false, false)
	if err != nil {
		log.Error("Failed to open snapshot tree", "err", err)
		return err
	}
	if ctx.NArg() > 1 {
		log.Error("Too many arguments given")
		return errors.New("too many arguments")
	}

	if ctx.NArg() == 1 {
		root, err = parseRoot(ctx.Args()[0])
		if err != nil {
			log.Error("Failed to resolve state root", "err", err)
			return err
		}
	}
	if err := evmStore.Snapshots().Verify(root); err != nil {
		log.Error("Failed to verfiy state", "root", root, "err", err)
		return err
	}
	log.Info("Verified the state", "root", root)
	return nil
}

// traverseState is a helper function used for pruning verification.
// Basically it just iterates the trie, ensure all nodes and associated
// contract codes are present.
func traverseState(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	if gdb.GetGenesisID() == nil {
		return errors.New("failed to open snapshot tree: genesis is not written")
	}
	chaindb := gdb.EvmStore().EvmDb

	if ctx.NArg() > 1 {
		log.Error("Too many arguments given")
		return errors.New("too many arguments")
	}
	var (
		root common.Hash
		err  error
	)
	if ctx.NArg() == 1 {
		root, err = parseRoot(ctx.Args()[0])
		if err != nil {
			log.Error("Failed to resolve state root", "err", err)
			return err
		}
		log.Info("Start traversing the state", "root", root)
	} else {
		root = common.Hash(gdb.GetBlockState().FinalizedStateRoot)
		log.Info("Start traversing the state", "root", root, "number", gdb.GetBlockState().LastBlock.Idx)
	}
	triedb := trie.NewDatabase(chaindb)
	t, err := trie.NewSecure(root, triedb)
	if err != nil {
		log.Error("Failed to open trie", "root", root, "err", err)
		return err
	}
	var (
		accounts   int
		slots      int
		codes      int
		lastReport time.Time
		start      = time.Now()
	)
	accIter := trie.NewIterator(t.NodeIterator(nil))
	for accIter.Next() {
		accounts += 1
		var acc state.Account
		if err := rlp.DecodeBytes(accIter.Value, &acc); err != nil {
			log.Error("Invalid account encountered during traversal", "err", err)
			return err
		}
		if acc.Root != types.EmptyRootHash {
			storageTrie, err := trie.NewSecure(acc.Root, triedb)
			if err != nil {
				log.Error("Failed to open storage trie", "root", acc.Root, "err", err)
				return err
			}
			storageIter := trie.NewIterator(storageTrie.NodeIterator(nil))
			for storageIter.Next() {
				slots += 1
			}
			if storageIter.Err != nil {
				log.Error("Failed to traverse storage trie", "root", acc.Root, "err", storageIter.Err)
				return storageIter.Err
			}
		}
		if !bytes.Equal(acc.CodeHash, evmstore.EmptyCode) {
			code := rawdb.ReadCode(chaindb, common.BytesToHash(acc.CodeHash))
			if len(code) == 0 {
				log.Error("Code is missing", "hash", common.BytesToHash(acc.CodeHash))
				return errors.New("missing code")
			}
			codes += 1
		}
		if time.Since(lastReport) > time.Second*8 {
			log.Info("Traversing state", "accounts", accounts, "slots", slots, "codes", codes, "elapsed", common.PrettyDuration(time.Since(start)))
			lastReport = time.Now()
		}
	}
	if accIter.Err != nil {
		log.Error("Failed to traverse state trie", "root", root, "err", accIter.Err)
		return accIter.Err
	}
	log.Info("State is complete", "accounts", accounts, "slots", slots, "codes", codes, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

// traverseRawState is a helper function used for pruning verification.
// Basically it just iterates the trie, ensure all nodes and associated
// contract codes are present. It's basically identical to traverseState
// but it will check each trie node.
func traverseRawState(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	if gdb.GetGenesisID() == nil {
		return errors.New("failed to open snapshot tree: genesis is not written")
	}
	chaindb := gdb.EvmStore().EvmDb

	if ctx.NArg() > 1 {
		log.Error("Too many arguments given")
		return errors.New("too many arguments")
	}
	var (
		root common.Hash
		err  error
	)
	if ctx.NArg() == 1 {
		root, err = parseRoot(ctx.Args()[0])
		if err != nil {
			log.Error("Failed to resolve state root", "err", err)
			return err
		}
		log.Info("Start traversing the state", "root", root)
	} else {
		root = common.Hash(gdb.GetBlockState().FinalizedStateRoot)
		log.Info("Start traversing the state", "root", root, "number", gdb.GetBlockState().LastBlock.Idx)
	}
	triedb := trie.NewDatabase(chaindb)
	t, err := trie.NewSecure(root, triedb)
	if err != nil {
		log.Error("Failed to open trie", "root", root, "err", err)
		return err
	}
	var (
		nodes      int
		accounts   int
		slots      int
		codes      int
		lastReport time.Time
		start      = time.Now()
	)
	accIter := t.NodeIterator(nil)
	for accIter.Next(true) {
		nodes += 1
		node := accIter.Hash()

		if node != (common.Hash{}) {
			// Check the present for non-empty hash node(embedded node doesn't
			// have their own hash).
			blob := rawdb.ReadTrieNode(chaindb, node)
			if len(blob) == 0 {
				log.Error("Missing trie node(account)", "hash", node)
				return errors.New("missing account")
			}
		}
		// If it's a leaf node, yes we are touching an account,
		// dig into the storage trie further.
		if accIter.Leaf() {
			accounts += 1
			var acc state.Account
			if err := rlp.DecodeBytes(accIter.LeafBlob(), &acc); err != nil {
				log.Error("Invalid account encountered during traversal", "err", err)
				return errors.New("invalid account")
			}
			if acc.Root != types.EmptyRootHash {
				storageTrie, err := trie.NewSecure(acc.Root, triedb)
				if err != nil {
					log.Error("Failed to open storage trie", "root", acc.Root, "err", err)
					return errors.New("missing storage trie")
				}
				storageIter := storageTrie.NodeIterator(nil)
				for storageIter.Next(true) {
					nodes += 1
					node := storageIter.Hash()

					// Check the present for non-empty hash node(embedded node doesn't
					// have their own hash).
					if node != (common.Hash{}) {
						blob := rawdb.ReadTrieNode(chaindb, node)
						if len(blob) == 0 {
							log.Error("Missing trie node(storage)", "hash", node)
							return errors.New("missing storage")
						}
					}
					// Bump the counter if it's leaf node.
					if storageIter.Leaf() {
						slots += 1
					}
				}
				if storageIter.Error() != nil {
					log.Error("Failed to traverse storage trie", "root", acc.Root, "err", storageIter.Error())
					return storageIter.Error()
				}
			}
			if !bytes.Equal(acc.CodeHash, evmstore.EmptyCode) {
				code := rawdb.ReadCode(chaindb, common.BytesToHash(acc.CodeHash))
				if len(code) == 0 {
					log.Error("Code is missing", "account", common.BytesToHash(accIter.LeafKey()))
					return errors.New("missing code")
				}
				codes += 1
			}
			if time.Since(lastReport) > time.Second*8 {
				log.Info("Traversing state", "nodes", nodes, "accounts", accounts, "slots", slots, "codes", codes, "elapsed", common.PrettyDuration(time.Since(start)))
				lastReport = time.Now()
			}
		}
	}
	if accIter.Error() != nil {
		log.Error("Failed to traverse state trie", "root", root, "err", accIter.Error())
		return accIter.Error()
	}
	log.Info("State is complete", "nodes", nodes, "accounts", accounts, "slots", slots, "codes", codes, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

func pruneGossip(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	keepEpochsInt := ctx.Int(PruneKeepEpochsFlag.Name)
	if keepEpochsInt < 0 {
		return fmt.Errorf("--%s must be non-negative, got %d", PruneKeepEpochsFlag.Name, keepEpochsInt)
	}
	keepEpochs := idx.Epoch(keepEpochsInt)
	currentEpoch := gdb.GetEpoch()
	if currentEpoch <= keepEpochs+1 {
		return fmt.Errorf("not enough epochs to prune: current=%d, keepEpochs=%d", currentEpoch, keepEpochs)
	}
	pruneUpTo := currentEpoch - keepEpochs - 1

	log.Warn("Pruning gossip epoch data — historical event/log queries will fail for pruned epochs",
		"pruneUpTo", pruneUpTo, "keepEpochs", keepEpochs)

	count, err := gdb.PruneEpochData(pruneUpTo)
	if err != nil {
		return err
	}
	log.Info("Gossip pruning complete", "deleted", count)
	return nil
}

func pruneReceipts(ctx *cli.Context) error {
	cfg := makeAllConfigs(ctx)
	rawDbs := makeDirectDBsProducer(cfg)
	gdb := makeGossipStore(rawDbs, cfg)
	defer gdb.Close()

	keepBlocksInt := ctx.Int(PruneKeepBlocksFlag.Name)
	if keepBlocksInt < 0 {
		return fmt.Errorf("--%s must be non-negative, got %d", PruneKeepBlocksFlag.Name, keepBlocksInt)
	}
	keepBlocks := idx.Block(keepBlocksInt)
	latestBlock := gdb.GetBlockState().LastBlock.Idx
	if latestBlock <= keepBlocks {
		return fmt.Errorf("not enough blocks to prune: latest=%d, keepBlocks=%d", latestBlock, keepBlocks)
	}
	pruneUpTo := latestBlock - keepBlocks

	log.Warn("Pruning EVM receipt data — eth_getTransactionReceipt will fail for pruned blocks",
		"pruneUpTo", pruneUpTo, "keepBlocks", keepBlocks)

	count, err := gdb.EvmStore().PruneReceiptsUpTo(pruneUpTo)
	if err != nil {
		return err
	}
	log.Info("Receipt pruning complete", "deleted", count)
	return nil
}

func parseRoot(input string) (common.Hash, error) {
	var h common.Hash
	if err := h.UnmarshalText([]byte(input)); err != nil {
		return h, err
	}
	return h, nil
}
