package gossip

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The tests in this file read the source code to pin how a restarted node rebuilds
// its payback cache. payback/payback_restart_determinism_test.go and
// payback_restart_simulation_test.go test the resulting values. See
// docs/payback-cache-restart-determinism.md for the reasons.

// TestServiceWarmsPaybackCacheBeforeForwardSealing pins that Start() warms the
// cache after RecoverEVM and before the block processor seals new blocks.
func TestServiceWarmsPaybackCacheBeforeForwardSealing(t *testing.T) {
	src, err := os.ReadFile("service.go")
	require.NoError(t, err)
	s := string(src)

	// The live cache is built once, empty, at service construction time.
	require.Contains(t, s, "svc.paybackCache, err = payback.NewPaybackCache(paybackStore,",
		"svc.paybackCache must be constructed via NewPaybackCache (empty) at service construction")

	// Locate Start() body.
	startIdx := strings.Index(s, "func (s *Service) Start()")
	require.GreaterOrEqual(t, startIdx, 0, "Service.Start must exist")
	nextFunc := strings.Index(s[startIdx+1:], "\nfunc ")
	var startBody string
	if nextFunc >= 0 {
		startBody = s[startIdx : startIdx+1+nextFunc]
	} else {
		startBody = s[startIdx:]
	}

	recoverIdx := strings.Index(startBody, "s.RecoverEVM()")
	require.GreaterOrEqual(t, recoverIdx, 0, "Start() must call RecoverEVM()")

	warmIdx := strings.Index(startBody, "s.WarmUpPaybackCache()")
	require.GreaterOrEqual(t, warmIdx, 0,
		"Start() must call s.WarmUpPaybackCache(), or a node that restarts mid-epoch "+
			"diverges from its peers")

	// The warm-up must run AFTER state recovery (so trailing EVM state exists).
	require.Greater(t, warmIdx, recoverIdx,
		"WarmUpPaybackCache() must be called after RecoverEVM()")

	// The warm-up must run BEFORE the block processor starts forward sealing.
	blockProcIdx := strings.Index(startBody, "s.blockProcTasks.Start(")
	require.GreaterOrEqual(t, blockProcIdx, 0, "Start() must start the block processor")
	require.Less(t, warmIdx, blockProcIdx,
		"WarmUpPaybackCache() must run before the block processor starts so the "+
			"first sealed block reads the warmed (correct) quotaUsed")
}

// TestWarmUpReplaysCurrentEpochIntoLiveCache pins that the warm-up feeds sealed
// blocks to the live cache with the same calls as the block processor, and finds
// each block's epoch the same way as ReexecuteBlocks.
func TestWarmUpReplaysCurrentEpochIntoLiveCache(t *testing.T) {
	src, err := os.ReadFile("c_block_callbacks.go")
	require.NoError(t, err)
	s := string(src)

	warmStart := strings.Index(s, "func (s *Service) WarmUpPaybackCache(")
	require.GreaterOrEqual(t, warmStart, 0, "WarmUpPaybackCache must exist")
	warmBody := s[warmStart:]

	// It must feed the LIVE cache (not a local copy) through the live lifecycle.
	require.Contains(t, warmBody, "s.paybackCache.PrepareForBlock(",
		"WarmUpPaybackCache must PrepareForBlock on the live s.paybackCache")
	require.Contains(t, warmBody, "s.paybackCache.AddTransaction(",
		"WarmUpPaybackCache must replay txs into the live s.paybackCache via AddTransaction")
	require.Contains(t, warmBody, "s.paybackCache.FinishBlock()",
		"WarmUpPaybackCache must FinishBlock on the live s.paybackCache")

	// The per-block epoch must be derived exactly as the live re-execution path:
	// GetHistoryEpochState(FindBlockEpoch(b)).Epoch.
	require.Contains(t, warmBody, "s.store.FindBlockEpoch(b)",
		"WarmUpPaybackCache must derive the block epoch via FindBlockEpoch, mirroring ReexecuteBlocks")
	require.Contains(t, warmBody, "s.store.GetHistoryEpochState(",
		"WarmUpPaybackCache must resolve epoch rules via GetHistoryEpochState, mirroring ReexecuteBlocks")
	require.Contains(t, warmBody, "es.Epoch, es.Rules,",
		"WarmUpPaybackCache must PrepareForBlock with the history epoch+rules, mirroring the live processor")
}

// TestGetConsensusCallbacksPassesLiveWarmedCache pins that the block processor gets
// s.paybackCache itself, not a copy. Start() then warms that same cache.
func TestGetConsensusCallbacksPassesLiveWarmedCache(t *testing.T) {
	src, err := os.ReadFile("c_block_callbacks.go")
	require.NoError(t, err)
	s := string(src)

	cbStart := strings.Index(s, "func (s *Service) GetConsensusCallbacks()")
	require.GreaterOrEqual(t, cbStart, 0, "GetConsensusCallbacks must exist")
	reexecStart := strings.Index(s, "func (s *Service) ReexecuteBlocks(")
	require.Greater(t, reexecStart, cbStart, "ReexecuteBlocks must follow GetConsensusCallbacks")
	cbBody := s[cbStart:reexecStart]

	require.Contains(t, cbBody, "s.paybackCache,",
		"GetConsensusCallbacks must pass s.paybackCache to the block processor; "+
			"Start() warms this cache before sealing so it carries the epoch's quotaUsed")
}

// TestReexecCacheIsLocalAndNotInstalledIntoLiveCache pins that ReexecuteBlocks
// uses its own cache. Writing to the live cache there as well would count the same
// refunds twice.
func TestReexecCacheIsLocalAndNotInstalledIntoLiveCache(t *testing.T) {
	src, err := os.ReadFile("c_block_callbacks.go")
	require.NoError(t, err)
	s := string(src)

	reexecStart := strings.Index(s, "func (s *Service) ReexecuteBlocks(")
	require.GreaterOrEqual(t, reexecStart, 0, "ReexecuteBlocks must exist")
	recoverStart := strings.Index(s, "func (s *Service) RecoverEVM(")
	require.Greater(t, recoverStart, reexecStart, "RecoverEVM must follow ReexecuteBlocks")
	reexecBody := s[reexecStart:recoverStart]

	// A local reexecCache is built inside ReexecuteBlocks.
	require.Contains(t, reexecBody, "reexecCache, err := payback.NewPaybackCache(",
		"ReexecuteBlocks must build a local reexecCache")

	// The local cache is passed to EVMModule.Start (not s.paybackCache).
	require.Contains(t, reexecBody, "reexecCache, es.Epoch)",
		"ReexecuteBlocks must pass reexecCache (not s.paybackCache) to EVMModule.Start")

	// Reading s.paybackCache.GetStore() to build reexecCache is fine, so only
	// writes are checked.
	require.NotContains(t, reexecBody, "s.paybackCache = ",
		"ReexecuteBlocks must NOT assign to s.paybackCache; warm-up belongs in WarmUpPaybackCache")
	for _, mergeSignal := range []string{
		"s.paybackCache.AddTransaction",
		"s.paybackCache.PrepareForBlock",
		"s.paybackCache.SetUsedMap",
		"s.paybackCache.LoadEpoch",
		"s.paybackCache.WarmUp",
		"s.paybackCache.Replay",
	} {
		require.NotContains(t, reexecBody, mergeSignal,
			"ReexecuteBlocks must NOT write into s.paybackCache via %s; warm-up belongs in WarmUpPaybackCache",
			mergeSignal)
	}
}

// TestReexecutionDoesNotReseal pins that ReexecuteBlocks does not call SetReceipts,
// so sealed receipts stay as they are, and commits under the sealed block.Root.
func TestReexecutionDoesNotReseal(t *testing.T) {
	src, err := os.ReadFile("c_block_callbacks.go")
	require.NoError(t, err)
	s := string(src)

	reexecStart := strings.Index(s, "func (s *Service) ReexecuteBlocks(")
	require.GreaterOrEqual(t, reexecStart, 0)
	recoverStart := strings.Index(s, "func (s *Service) RecoverEVM(")
	require.Greater(t, recoverStart, reexecStart)
	reexecBody := s[reexecStart:recoverStart]

	require.NotContains(t, reexecBody, "SetReceipts",
		"ReexecuteBlocks must NOT call SetReceipts")

	require.Contains(t, reexecBody, "s.store.evm.Commit(b, block.Root, false)",
		"ReexecuteBlocks must commit under the already-sealed block.Root")
}

// TestRecoverEVMOnlyReexecutesTrailingUnpersistedBlocks pins that recovery skips
// blocks whose EVM state is already on disk.
func TestRecoverEVMOnlyReexecutesTrailingUnpersistedBlocks(t *testing.T) {
	src, err := os.ReadFile("c_block_callbacks.go")
	require.NoError(t, err)
	s := string(src)

	require.Contains(t, s, "s.store.evm.HasStateDB(block.Root)",
		"RecoverEVM must locate the recovery anchor via HasStateDB")
	require.Contains(t, s, "s.ReexecuteBlocks(b, start)",
		"RecoverEVM must re-derive only the trailing [anchor, head] window")
}

// TestLiveBlockPathStoresReceipts pins that the live block processor stores the
// receipts.
func TestLiveBlockPathStoresReceipts(t *testing.T) {
	src, err := os.ReadFile("block_processor.go")
	require.NoError(t, err)
	s := string(src)

	require.Contains(t, s, "bp.store.evm.SetReceipts(bp.blockCtx.Idx, allReceipts)",
		"the live block processor must store the receipts")
}
