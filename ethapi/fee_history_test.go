package ethapi

import (
	"context"
	"math"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
)

type feeHistoryBackend struct{ stubBackend }

func (*feeHistoryBackend) ResolveRpcBlockNumberOrHash(_ context.Context, block rpc.BlockNumberOrHash) (idx.Block, error) {
	return idx.Block(*block.BlockNumber), nil
}

func (*feeHistoryBackend) HeaderByNumber(_ context.Context, number rpc.BlockNumber) (*evmcore.EvmHeader, error) {
	return &evmcore.EvmHeader{GasUsed: uint64(number), GasLimit: 4}, nil
}

func TestFeeHistoryRewardListsNotShared(t *testing.T) {
	api := NewPublicEthereumAPI(&feeHistoryBackend{})
	history, err := api.FeeHistory(t.Context(), 2, 3, []float64{50})
	require.NoError(t, err)
	require.Equal(t, uint64(2), history.OldestBlock.ToInt().Uint64())
	require.Equal(t, []float64{0.5, 0.75}, history.GasUsedRatio)
	require.Len(t, history.Reward, 2)
	for _, row := range history.Reward {
		require.Len(t, row, 1)
		require.NotNil(t, row[0])
	}

	history.Reward[0][0] = nil
	require.NotNil(t, history.Reward[1][0], "replacing an entry in one block's reward list must leave the next block intact")
}

func TestGasUsedRatio(t *testing.T) {
	cases := []struct {
		name     string
		gasUsed  uint64
		gasLimit uint64
		want     float64
	}{
		{
			name:     "typical block at MaxBlockGas",
			gasUsed:  5_000_000,
			gasLimit: 20_500_000,
			want:     5_000_000.0 / 20_500_000.0,
		},
		{
			name:     "empty block",
			gasUsed:  0,
			gasLimit: 20_500_000,
			want:     0.0,
		},
		{
			name:     "fully used block",
			gasUsed:  20_500_000,
			gasLimit: 20_500_000,
			want:     1.0,
		},
		{
			name:     "zero gas limit must not panic or produce NaN",
			gasUsed:  0,
			gasLimit: 0,
			want:     0.0,
		},
		{
			name:     "zero gas limit with nonzero used must not divide-by-zero",
			gasUsed:  1_000_000,
			gasLimit: 0,
			want:     0.0,
		},
		{
			name:     "malformed header where used exceeds limit is clamped to 1.0",
			gasUsed:  30_000_000,
			gasLimit: 20_500_000,
			want:     1.0,
		},
	}

	const epsilon = 1e-12
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := gasUsedRatio(tc.gasUsed, tc.gasLimit)
			if math.IsNaN(got) {
				t.Fatalf("gasUsedRatio(%d, %d) returned NaN", tc.gasUsed, tc.gasLimit)
			}
			if math.IsInf(got, 0) {
				t.Fatalf("gasUsedRatio(%d, %d) returned Inf", tc.gasUsed, tc.gasLimit)
			}
			if math.Abs(got-tc.want) > epsilon {
				t.Fatalf("gasUsedRatio(%d, %d) = %v, want %v", tc.gasUsed, tc.gasLimit, got, tc.want)
			}
		})
	}
}
