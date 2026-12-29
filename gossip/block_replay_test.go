package gossip

import (
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/opera"
)

// A replay needs the parent's own rules too, not only the block's. Without
// them, GetHeader silently falls back to empty rules, and so to a nil base
// fee, when the parent's own epoch's rules are pruned: getBlock (in
// evm_state_reader.go) looks up the parent's rules by the epoch encoded in
// its Atropos hash, and uses a zero-value opera.Rules, with London false,
// when that epoch's history is gone. A nil base fee looks exactly like a
// real pre-London parent, so without the check below, this would be silently
// treated as one instead of failing the replay. This is the same case as
// TestTraceReplayWithoutParentEpochState in tx_trace_replay_test.go, with the
// store filled by hand instead of run through a real chain, because nothing
// about reaching this check depends on consensus, blocks or emitters: the
// test only needs processingBaseFee to see a parent epoch whose history
// lookup comes back nil.
func TestProcessingBaseFeeWithoutParentEpochState(t *testing.T) {
	store := NewMemStore()
	defer store.Close()

	const parentEpoch, blockNum = idx.Epoch(5), idx.Block(100)
	parent := fakeEventForEpoch(parentEpoch)
	store.SetBlock(blockNum-1, &inter.Block{Atropos: parent.ID()})
	// deliberately not calling SetHistoryBlockEpochState for parentEpoch: that
	// is the pruned history this test is about.
	store.SetEpochBlock(0, parentEpoch)

	b := &EthAPIBackend{svc: &Service{store: store}, state: NewEvmStateReader(store)}
	rules := opera.Rules{}
	rules.Upgrades.London = true
	rules.Economy.MinGasPrice = big.NewInt(1e9)
	block := &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(int64(blockNum))}}

	_, err := b.processingBaseFee(block, rules)
	require.ErrorContains(t, err, "parent of block")
}
