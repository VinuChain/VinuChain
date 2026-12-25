package payback

import (
	"math/big"
	"runtime"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
)

const testPrevEpochSec = 600

func testPrevEpochState() *iblockproc.EpochState {
	return &iblockproc.EpochState{
		PrevEpochStart: inter.Timestamp(1000 * time.Second),
		EpochStart:     inter.Timestamp((1000 + testPrevEpochSec) * time.Second),
	}
}

func newEpochStateTestCache(store Store) *PaybackCache {
	return &PaybackCache{
		PaybackUsedMap: make(map[common.Address]*big.Int),
		StakesMap:      make(map[idx.Epoch]*EpochStakes),
		store:          store,
	}
}

// latePublishStore publishes the previous epoch's state at the one moment that
// getPaybackData has to re-check for: after it saw no state under the read
// lock, and before it takes the write lock.
type latePublishStore struct {
	countingStore
	pc *PaybackCache
}

// GetCurrentEpoch is called under the read lock while there is no block context.
func (s *latePublishStore) GetCurrentEpoch() idx.Epoch {
	ctx := &blockContext{epoch: 5}
	s.pc.blkCtx = ctx
	go func() {
		s.pc.mu.Lock()
		defer s.pc.mu.Unlock()
		ctx.prevEpochState = testPrevEpochState()
		ctx.prevEpochStateLoaded = true
	}()
	// TryRLock fails once the writer is queued. From then on the writer runs
	// before any later Lock call.
	for s.pc.mu.TryRLock() {
		s.pc.mu.RUnlock()
		runtime.Gosched()
	}
	return ctx.epoch
}

func TestGetPaybackData_UsesStatePublishedBeforeWriteLock(t *testing.T) {
	store := &latePublishStore{}
	store.pc = newEpochStateTestCache(store)

	epoch, quotaUsed, duration, ok := store.pc.getPaybackData(common.HexToAddress("0x1111"))
	require.True(t, ok)
	require.Equal(t, idx.Epoch(5), epoch)
	require.Zero(t, quotaUsed.Sign())
	require.Equal(t, int64(testPrevEpochSec), duration)
	require.Zero(t, store.getHistoryEpochStateCalls.Load(), "the published state must be used, not loaded again")
}

// slowLoadStore runs whileLoading during the first GetHistoryEpochState call.
type slowLoadStore struct {
	stubStore
	calls        atomic.Int64
	whileLoading func()
}

func (s *slowLoadStore) GetHistoryEpochState(idx.Epoch) *iblockproc.EpochState {
	if s.calls.Add(1) == 1 {
		s.whileLoading()
	}
	return testPrevEpochState()
}

func TestGetPaybackData_WaitsForOtherLoader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type result struct {
			epoch    idx.Epoch
			duration int64
			ok       bool
		}
		waiter := make(chan result, 1)
		store := &slowLoadStore{}
		pc := newEpochStateTestCache(store)
		store.whileLoading = func() {
			go func() {
				epoch, _, duration, ok := pc.getPaybackData(common.HexToAddress("0x2222"))
				waiter <- result{epoch, duration, ok}
			}()
			// returns once the second caller is blocked, or has finished
			synctest.Wait()
			require.Empty(t, waiter, "the second caller must wait for the first one's load")
		}

		pc.PrepareForBlock(5, opera.Rules{}, time.Now())
		epoch, _, duration, ok := pc.getPaybackData(common.HexToAddress("0x1111"))
		want := result{5, testPrevEpochSec, true}
		require.Equal(t, want, result{epoch, duration, ok})
		require.Equal(t, want, <-waiter)
		require.Equal(t, int64(1), store.calls.Load(), "the state must be loaded once")
	})
}
