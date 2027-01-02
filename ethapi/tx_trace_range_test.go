package ethapi

import (
	"context"
	"errors"
	"math"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
)

// The stub rejects reads outside the expected set of blocks.
type filterRangeBackend struct {
	Backend
	head rpc.BlockNumber
	mu   sync.Mutex
	want map[rpc.BlockNumber]bool
}

func (b *filterRangeBackend) CurrentBlock() *evmcore.EvmBlock {
	return &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(int64(b.head))}}
}

func (b *filterRangeBackend) BlockByNumber(_ context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.want[n] {
		return nil, errors.New("unexpected block read")
	}
	delete(b.want, n)
	return nil, nil
}

func TestFilterBlockRange(t *testing.T) {
	const last = rpc.BlockNumber(math.MaxInt64)
	for _, tc := range []struct {
		name                  string
		head, from, to, first rpc.BlockNumber
		reads                 int
	}{
		{"end at head", 5, 4, 7, 4, 2},
		{"above head", 5, 6, 7, 0, 0},
		{"one block", 5, 4, 4, 4, 1},
		{"reversed", 5, 4, 3, 0, 0},
		{"last block", last, last, last, last, 1},
		{"last two blocks", last, last - 1, last, last - 1, 2},
		{"latest", 5, rpc.LatestBlockNumber, rpc.PendingBlockNumber, 5, 1},
		{"pending", 5, rpc.PendingBlockNumber, rpc.LatestBlockNumber, 5, 1},
		{"earliest", 5, rpc.EarliestBlockNumber, 1, 0, 2},
		{"at limit", 1000, 1, 1000, 1, 1000},
		{"over limit", 1001, 1, 1001, 0, -1},
		{"over limit before clipping", 5, 1, 1001, 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, page := range []struct {
				name         string
				count, after uint
			}{{"parallel", 0, 0}, {"count", 10, 0}, {"after", 0, 1}} {
				t.Run(page.name, func(t *testing.T) {
					b := &filterRangeBackend{head: tc.head, want: make(map[rpc.BlockNumber]bool)}
					for i := 0; i < tc.reads; i++ {
						b.want[tc.first+rpc.BlockNumber(i)] = true
					}
					from, to := rpc.BlockNumberOrHashWithNumber(tc.from), rpc.BlockNumberOrHashWithNumber(tc.to)
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					got, err := NewPublicTxTraceAPI(b).Filter(ctx, FilterArgs{FromBlock: &from, ToBlock: &to, Count: page.count, After: page.after})
					cancel()
					if tc.reads < 0 {
						require.ErrorContains(t, err, "block range too large")
						require.Nil(t, got)
					} else {
						require.NoError(t, err, "%+v", page)
						require.NotNil(t, got)
						require.NotNil(t, *got)
						require.Empty(t, *got)
					}
					require.Empty(t, b.want, "%+v", page)
				})
			}
		})
	}
}

func TestFilterRangeCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// No backend calls are needed when the request is already cancelled.
	for _, args := range []FilterArgs{{}, {Count: 1}, {After: 1}} {
		got, err := NewPublicTxTraceAPI(nil).Filter(ctx, args)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
	}
}

type filterHeadBackend struct {
	*savedTracesBackend
	current func() *evmcore.EvmBlock
}

func (b filterHeadBackend) CurrentBlock() *evmcore.EvmBlock { return b.current() }

func TestFilterRangeCancelledDuringLookup(t *testing.T) {
	from := rpc.BlockNumberOrHashWithNumber(4)
	for _, page := range []FilterArgs{{}, {Count: 1}, {After: 1}} {
		ctx, cancel := context.WithCancel(context.Background())
		blocks := newSavedTracesBackend(1, 1)
		b := filterHeadBackend{blocks, func() *evmcore.EvmBlock {
			cancel()
			return blocks.CurrentBlock()
		}}
		page.FromBlock = &from
		got, err := NewPublicTxTraceAPI(b).Filter(ctx, page)
		cancel()
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
	}
}

func TestFilterRangeUnavailable(t *testing.T) {
	for _, block := range []*evmcore.EvmBlock{nil, {}, {EvmHeader: evmcore.EvmHeader{Number: big.NewInt(-1)}}} {
		got, err := NewPublicTxTraceAPI(&cachedBlockBackend{block: block}).Filter(context.Background(), FilterArgs{})
		require.EqualError(t, err, "current block unavailable")
		require.Nil(t, got)
	}
}

func TestFilterRangeUnavailableDuringRead(t *testing.T) {
	one := rpc.BlockNumberOrHashWithNumber(1)
	for _, page := range []FilterArgs{{}, {Count: 1}, {After: 1}} {
		blocks := newSavedTracesBackend(1, 1)
		var calls atomic.Int32
		b := filterHeadBackend{blocks, func() *evmcore.EvmBlock {
			if calls.Add(1) == 1 {
				return blocks.CurrentBlock()
			}
			return nil
		}}
		page.FromBlock, page.ToBlock = &one, &one
		got, err := NewPublicTxTraceAPI(b).Filter(context.Background(), page)
		require.EqualError(t, err, "current block unavailable")
		require.Nil(t, got)
	}
}

func TestFilterRangeResults(t *testing.T) {
	api := NewPublicTxTraceAPI(newSavedTracesBackend(2, 2))
	from := rpc.BlockNumberOrHashWithNumber(1)
	to := rpc.BlockNumberOrHashWithNumber(5)
	for _, page := range []struct {
		count, after uint
		want         [][]uint32
	}{
		{0, 0, [][]uint32{{1, 0}, {1, 1}, {2, 0}, {2, 1}}},
		{2, 1, [][]uint32{{1, 1}, {2, 0}}},
		{0, 3, [][]uint32{{2, 1}}},
	} {
		got, err := api.Filter(context.Background(), FilterArgs{FromBlock: &from, ToBlock: &to, Count: page.count, After: page.after})
		require.NoError(t, err)
		require.Len(t, *got, len(page.want))
		for i, want := range page.want {
			require.Equal(t, want, (*got)[i].TraceAddress)
		}
	}
}
