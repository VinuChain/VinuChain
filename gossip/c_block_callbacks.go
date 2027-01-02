package gossip

import (
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/lachesis"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/metrics"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/payback"
	"github.com/Fantom-foundation/go-opera/utils/signers/internaltx"
)

var (
	// Ethereum compatible metrics set (see go-ethereum/core)

	headBlockGauge     = metrics.GetOrRegisterGauge("chain/head/block", nil)
	headHeaderGauge    = metrics.GetOrRegisterGauge("chain/head/header", nil)
	headFastBlockGauge = metrics.GetOrRegisterGauge("chain/head/receipt", nil)

	accountReadTimer   = metrics.GetOrRegisterTimer("chain/account/reads", nil)
	accountHashTimer   = metrics.GetOrRegisterTimer("chain/account/hashes", nil)
	accountUpdateTimer = metrics.GetOrRegisterTimer("chain/account/updates", nil)
	accountCommitTimer = metrics.GetOrRegisterTimer("chain/account/commits", nil)

	storageReadTimer   = metrics.GetOrRegisterTimer("chain/storage/reads", nil)
	storageHashTimer   = metrics.GetOrRegisterTimer("chain/storage/hashes", nil)
	storageUpdateTimer = metrics.GetOrRegisterTimer("chain/storage/updates", nil)
	storageCommitTimer = metrics.GetOrRegisterTimer("chain/storage/commits", nil)

	snapshotAccountReadTimer = metrics.GetOrRegisterTimer("chain/snapshot/account/reads", nil)
	snapshotStorageReadTimer = metrics.GetOrRegisterTimer("chain/snapshot/storage/reads", nil)
	snapshotCommitTimer      = metrics.GetOrRegisterTimer("chain/snapshot/commits", nil)

	blockInsertTimer    = metrics.GetOrRegisterTimer("chain/inserts", nil)
	blockExecutionTimer = metrics.GetOrRegisterTimer("chain/execution", nil)
	blockWriteTimer     = metrics.GetOrRegisterTimer("chain/write", nil)
	blockAgeGauge       = metrics.GetOrRegisterGauge("chain/block/age", nil)
)

type ExtendedTxPosition struct {
	evmstore.TxPosition
	EventCreator idx.ValidatorID
}

// GetConsensusCallbacks returns single (for Service) callback instance.
func (s *Service) GetConsensusCallbacks() lachesis.ConsensusCallbacks {
	bp := &BlockProcessor{
		parallelTasks: s.blockProcTasks,
		wg:            &s.blockProcWg,
		blockBusyFlag: &s.blockBusyFlag,
		store:         s.store,
		blockProc:     s.blockProcModules,
		txIndex:       s.config.TxIndex,
		feed:          &s.feed,
		emitters:      &s.emitters,
		verWatcher:    s.verWatcher,
		pc:            s.paybackCache,
	}
	return lachesis.ConsensusCallbacks{
		BeginBlock: bp.Begin,
	}
}

func (s *Service) ReexecuteBlocks(from, to idx.Block) {
	blockProc := s.blockProcModules
	upgradeHeights := s.store.GetUpgradeHeights()
	evmStateReader := s.GetEvmStateReader()

	// Use a fresh PaybackCache for re-execution to avoid residual quota
	// data from the live cache producing incorrect FeeRefund values.
	reexecCache, err := payback.NewPaybackCache(s.paybackCache.GetStore(), s.store.GetRules().Economy.QuotaCacheMaxAddresses)
	if err != nil {
		log.Crit("Failed to create re-execution PaybackCache", "err", err)
	}

	prev := s.store.GetBlock(from)
	if prev == nil {
		log.Crit("Re-execution start block not found", "block", from)
	}
	for b := from + 1; b <= to; b++ {
		block := s.store.GetBlock(b)
		if block == nil {
			log.Crit("Re-execution block not found", "block", b)
		}
		blockCtx := iblockproc.BlockCtx{
			Idx:     b,
			Time:    block.Time,
			Atropos: block.Atropos,
		}
		statedb, err := s.store.evm.StateDB(prev.Root)
		if err != nil {
			// log.Crit exits without flush — acceptable here because a
			// corrupt state root during re-execution means the database is
			// unrecoverable; continuing would produce wrong chain state.
			log.Crit("Failure to re-execute blocks", "err", err)
		}
		epoch := s.store.FindBlockEpoch(b)
		if epoch == 0 {
			log.Crit("Block epoch mapping not found", "block", b)
		}
		es := s.store.GetHistoryEpochState(epoch)
		if es == nil {
			log.Crit("Epoch state not found for re-execution", "block", b, "epoch", epoch)
		}

		evmProcessor := blockProc.EVMModule.Start(blockCtx, statedb, evmStateReader, func(t *types.Log) {}, es.Rules, opera.DefaultVMConfig, es.Rules.EvmChainConfig(upgradeHeights), reexecCache, es.Epoch)
		txs := s.store.GetBlockTxs(b, block)
		evmProcessor.Execute(txs)
		evmProcessor.Finalize()
		if err := s.store.evm.Commit(b, block.Root, false); err != nil {
			log.Crit("Failed to commit EVM state during re-execution", "block", b, "err", err)
		}
		s.store.evm.Cap()
		s.mayCommit(false)
		prev = block
	}
}

func (s *Service) RecoverEVM() {
	start := s.store.GetLatestBlockIndex()
	for b := start; b >= 1 && b > start-20000; b-- {
		block := s.store.GetBlock(b)
		if block == nil {
			break
		}
		if s.store.evm.HasStateDB(block.Root) {
			if b != start {
				s.Log.Warn("Reexecuting blocks after abrupt stopping", "from", b, "to", start)
				s.ReexecuteBlocks(b, start)
			}
			break
		}
	}
}

// warmUpProgressInterval is how many blocks the payback warm-up handles between two logs.
const warmUpProgressInterval = 10000

// WarmUpPaybackCache fills s.paybackCache from the sealed blocks of the previous epoch
// (E-1) and the current epoch (E). The cache exists only in memory, and the fee refunds
// in new blocks depend on it. Without this, a restarted node could seal a different
// block.Root than its peers.
//
// It stops the node if data is missing, for example receipts that were never stored
// because TxIndex was off. Only data at the start of the range may be missing, because
// pruned and genesis-imported nodes don't have all old data. Those blocks are skipped
// with a warning. If no block is readable, the cache stays empty.
//
// Known limit: PaybackV2 and PaybackV2Patch change Economy.QuotaCacheAddress inside a
// block. The warm-up uses the old rules for that whole block, so it can miss stakes in
// it or add wrong ones. See docs/payback-cache-restart-determinism.md.
func (s *Service) WarmUpPaybackCache() {
	if s.paybackCache == nil {
		return
	}

	currentEpoch := s.store.GetEpoch()
	if currentEpoch < 1 {
		return
	}

	head := s.store.GetLatestBlockIndex()
	if head < 1 {
		return
	}

	firstBlock := s.paybackWarmUpFirstBlock(currentEpoch, head)
	if firstBlock < 1 {
		firstBlock = 1
	}
	if firstBlock > head {
		return
	}

	signer := types.LatestSignerForChainID(s.store.GetEvmChainConfig().ChainID)

	warmed := 0
	seenAny := false
	leadingGap := 0
	for b := firstBlock; b <= head; b++ {
		if (b-firstBlock)%warmUpProgressInterval == 0 && b != firstBlock {
			s.Log.Info("Warming payback cache (replaying current epoch window)",
				"block", b, "fromBlock", firstBlock, "toBlock", head)
		}

		block := s.store.GetBlock(b)
		if block == nil {
			if !seenAny {
				leadingGap++
				continue
			}
			s.Log.Crit("WarmUpPaybackCache: block missing inside the replay window — "+
				"the payback cache cannot be reconstructed completely; refusing to start "+
				"rather than seal divergent FeeRefund/block.Root",
				"block", b, "fromBlock", firstBlock, "toBlock", head)
		}

		epoch := s.store.FindBlockEpoch(b)
		if epoch == 0 {
			if !seenAny {
				leadingGap++
				continue
			}
			s.Log.Crit("WarmUpPaybackCache: cannot resolve epoch for a block inside the replay window",
				"block", b, "fromBlock", firstBlock, "toBlock", head)
		}
		es := s.store.GetHistoryEpochState(epoch)
		if es == nil {
			if !seenAny {
				leadingGap++
				continue
			}
			s.Log.Crit("WarmUpPaybackCache: missing history epoch state for a block inside the replay window",
				"block", b, "epoch", epoch, "fromBlock", firstBlock, "toBlock", head)
		}
		if !seenAny {
			seenAny = true
			if leadingGap > 0 {
				s.Log.Warn("WarmUpPaybackCache: skipped leading blocks absent from the store "+
					"(genesis import or pruning); replay effectively starts here",
					"skipped", leadingGap, "firstReadableBlock", b, "fromBlock", firstBlock, "toBlock", head)
			}
		}

		txs := s.store.GetBlockTxs(b, block)

		receipts := s.rawWarmUpReceipts(b, len(txs))
		if receipts == nil {
			if len(txs) > 0 {
				if !s.config.TxIndex {
					s.Log.Crit("WarmUpPaybackCache: cannot warm payback cache because TxIndex is disabled — "+
						"receipts for the replay window (epochs E-1..E) were never persisted, so this node "+
						"would seal divergent FeeRefund/block.Root. Merely enabling TxIndex does NOT "+
						"backfill receipts for already-sealed blocks: re-sync this node (snapshot or "+
						"genesis re-import) with TxIndex enabled.",
						"block", b, "epoch", currentEpoch)
				}
				s.Log.Crit("WarmUpPaybackCache: receipts missing for a tx-bearing block in the replay window — "+
					"the payback cache cannot be reconstructed and forward sealing would diverge. "+
					"Causes: receipt-store corruption, pruning of recent receipts, or a previous run "+
					"with TxIndex disabled (enabling TxIndex does NOT backfill already-sealed blocks); "+
					"re-sync the node (snapshot or genesis re-import).",
					"block", b, "epoch", currentEpoch, "txs", len(txs))
			}
			continue
		}

		s.paybackCache.PrepareForBlock(es.Epoch, es.Rules, block.Time.Time())
		for i, tx := range txs {
			if i >= len(receipts) || receipts[i] == nil {
				continue
			}
			// AddTransaction reads the cached sender and skips a tx without one. As in
			// the block processor, internal txs get no cached sender.
			if !internaltx.IsInternal(tx) {
				if _, err := types.Sender(signer, tx); err != nil {
					continue
				}
			}
			if err := s.paybackCache.AddTransaction(tx, receipts[i]); err != nil {
				s.Log.Error("WarmUpPaybackCache: failed to replay tx into payback cache",
					"block", b, "tx", tx.Hash(), "err", err)
			}
		}
		s.paybackCache.FinishBlock()
		warmed++
	}

	if !seenAny {
		s.Log.Warn("WarmUpPaybackCache: no readable block in the replay window; payback cache NOT warmed",
			"skipped", leadingGap, "fromBlock", firstBlock, "toBlock", head, "epoch", currentEpoch)
		return
	}

	s.Log.Info("Warmed payback cache for current epoch",
		"epoch", currentEpoch, "fromBlock", firstBlock, "toBlock", head, "blocks", warmed)
}

// paybackWarmUpFirstBlock returns the first block of the epoch before currentEpoch, or
// block 1 if it can't find that block. It must not return a later block: the cache would
// then miss refunds or stakes.
func (s *Service) paybackWarmUpFirstBlock(currentEpoch idx.Epoch, head idx.Block) idx.Block {
	// The state of epoch N is written when epoch N-1 is sealed, so its LastBlock is the
	// last block of epoch N-1.
	if currentEpoch > 1 {
		if prevBs, _ := s.store.GetHistoryBlockEpochState(currentEpoch - 1); prevBs != nil {
			return prevBs.LastBlock.Idx + 1
		}
	} else if currentEpoch == 1 {
		return 1
	}

	// Pruned and genesis-imported nodes may not have that state. Search back from head.
	targetEpoch := currentEpoch - 1
	firstOfPrev := idx.Block(0)
	scanned := 0
	for b := head; b >= 1; b-- {
		e := s.store.FindBlockEpoch(b)
		if e == targetEpoch {
			firstOfPrev = b
		} else if e != 0 && e < targetEpoch && firstOfPrev != 0 {
			break
		}
		scanned++
		if scanned%warmUpProgressInterval == 0 {
			s.Log.Warn("WarmUpPaybackCache: scanning backwards for epoch-boundary start (epoch history unavailable)",
				"currentEpoch", currentEpoch, "scannedFromHead", scanned, "atBlock", b)
		}
	}
	if firstOfPrev > 0 {
		return firstOfPrev
	}
	s.Log.Warn("WarmUpPaybackCache: epoch-boundary history unavailable and no E-1 block found; replaying from block 1",
		"currentEpoch", currentEpoch, "head", head)
	return 1
}

// rawWarmUpReceipts returns the receipts of block b with only the fields that
// AddTransaction reads, or nil if they are missing or don't match the number of txs.
//
// It does not use evmstore.GetReceipts, which puts its result in the receipts cache that
// the RPC reads, and stops the node with an unclear error if receipts are missing.
func (s *Service) rawWarmUpReceipts(b idx.Block, txCount int) types.Receipts {
	if txCount == 0 {
		return types.Receipts{}
	}
	stored, _ := s.store.evm.GetRawReceipts(b)
	if len(stored) == 0 {
		return nil
	}
	if len(stored) != txCount {
		s.Log.Warn("WarmUpPaybackCache: stored receipt count does not match tx count",
			"block", b, "receipts", len(stored), "txs", txCount)
		return nil
	}
	receipts := make(types.Receipts, len(stored))
	prevCumulative := uint64(0)
	for i, r := range stored {
		rc := (*types.Receipt)(r)
		gasUsed := rc.CumulativeGasUsed
		if i > 0 {
			gasUsed = rc.CumulativeGasUsed - prevCumulative
		}
		prevCumulative = rc.CumulativeGasUsed
		receipts[i] = &types.Receipt{
			Status:    rc.Status,
			GasUsed:   gasUsed,
			FeeRefund: rc.FeeRefund,
		}
	}
	return receipts
}

// spillBlockEvents excludes first events which exceed MaxBlockGas
func spillBlockEvents(store *Store, block *inter.Block, network opera.Rules) (*inter.Block, inter.EventPayloads) {
	fullEvents := make(inter.EventPayloads, len(block.Events))
	if len(block.Events) == 0 {
		return block, fullEvents
	}
	gasPowerUsedSum := uint64(0)
	// iterate in reversed order
	for i := len(block.Events) - 1; ; i-- {
		id := block.Events[i]
		e := store.GetEventPayload(id)
		if e == nil {
			// log.Crit exits without flush — acceptable here because a missing
			// confirmed event indicates store corruption; block assembly cannot
			// continue with incomplete data.
			log.Crit("Block event not found", "event", id.String())
		}
		fullEvents[i] = e
		gasPowerUsedSum += e.GasPowerUsed()
		// stop if limit is exceeded, erase [:i] events
		if gasPowerUsedSum > network.Blocks.MaxBlockGas {
			// spill
			block.Events = block.Events[i+1:]
			fullEvents = fullEvents[i+1:]
			break
		}
		if i == 0 {
			break
		}
	}
	return block, fullEvents
}

func mergeCheaters(a, b lachesis.Cheaters) lachesis.Cheaters {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		cp := make(lachesis.Cheaters, len(b))
		copy(cp, b)
		return cp
	}
	aSet := a.Set()
	merged := make(lachesis.Cheaters, 0, len(b)+len(a))
	merged = append(merged, a...)
	for _, v := range b {
		if _, ok := aSet[v]; !ok {
			merged = append(merged, v)
		}
	}
	return merged
}
