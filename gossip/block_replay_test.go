package gossip

import (
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
)

// A replay needs the parent's own rules too, not only the block's. Without
// them, GetHeader silently falls back to empty rules, and so to a nil base
// fee, when the parent's own epoch's rules are pruned: getBlock (in
// evm_state_reader.go) looks up the parent's rules by the epoch encoded in
// its Atropos hash, and uses a zero-value opera.Rules, with London false,
// when that epoch's history is gone. A nil base fee looks exactly like a
// real pre-London parent, so without the check below, this would be silently
// treated as one instead of failing the replay. The store is filled by hand,
// because the check doesn't depend on consensus, blocks or emitters.
func TestProcessingBaseFeeWithoutParentEpochState(t *testing.T) {
	store := NewMemStore()
	defer store.Close()

	const parentEpoch, blockNum = idx.Epoch(5), idx.Block(100)
	parent := fakeEventForEpoch(parentEpoch)
	store.SetBlock(blockNum-1, &inter.Block{Atropos: parent.ID()})
	// deliberately not calling SetHistoryBlockEpochState for parentEpoch: that
	// is the pruned history this test is about.

	b := &EthAPIBackend{svc: &Service{store: store}, state: NewEvmStateReader(store)}
	rules := opera.Rules{}
	rules.Upgrades.London = true
	rules.Economy.MinGasPrice = big.NewInt(1e9)
	block := &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(int64(blockNum))}}

	_, err := b.processingBaseFee(block, rules)
	require.ErrorContains(t, err, "the rules of epoch 5, the parent of block 100, are not available")
}

// The first London block's parent has no base fee, and gets the initial one.
// A parent that the chain says is a London block must have one. The store is
// filled by hand, as above.
func TestProcessingBaseFeeAfterParentWithoutOne(t *testing.T) {
	const parentEpoch, blockNum = idx.Epoch(5), idx.Block(100)
	rules := opera.Rules{}
	rules.Upgrades.Berlin, rules.Upgrades.London = true, true
	rules.Economy.MinGasPrice = big.NewInt(1000)
	before := rules
	before.Upgrades.London = false

	for _, londonAt := range []idx.Block{blockNum, 0} {
		store := NewMemStore()
		store.SetBlockEpochState(iblockproc.BlockState{}, iblockproc.EpochState{Epoch: parentEpoch + 1, Rules: rules})
		store.SetHistoryBlockEpochState(parentEpoch, iblockproc.BlockState{}, iblockproc.EpochState{Epoch: parentEpoch, Rules: before})
		if londonAt != 0 {
			store.AddUpgradeHeight(opera.UpgradeHeight{Upgrades: before.Upgrades})
		}
		store.AddUpgradeHeight(opera.UpgradeHeight{Upgrades: rules.Upgrades, Height: londonAt})
		store.SetBlock(blockNum-1, &inter.Block{Atropos: fakeEventForEpoch(parentEpoch).ID()})

		b := &EthAPIBackend{svc: &Service{store: store}, state: NewEvmStateReader(store)}
		block := &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(int64(blockNum))}}
		fee, err := b.processingBaseFee(block, rules)
		if londonAt == blockNum {
			require.NoError(t, err)
			require.Equal(t, big.NewInt(params.InitialBaseFee), fee)
		} else {
			require.ErrorContains(t, err, "parent of block 100 has no base fee")
		}
		store.Close()
	}
}
