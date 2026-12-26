package payback

import (
	"math/big"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
)

type rpcHistoryStore struct{ rpcStubStore }

func (s *rpcHistoryStore) GetHistoryEpochState(epoch idx.Epoch) *iblockproc.EpochState {
	if epoch != s.epoch-1 {
		return nil
	}
	return &iblockproc.EpochState{PrevEpochStart: inter.FromUnix(100), EpochStart: inter.FromUnix(103)}
}

func TestGetAvailablePaybackByAddressRPC_ReadOnly(t *testing.T) {
	rules := opera.FakeNetRules()
	rules.Upgrades.Podgorica = true
	rules.Economy.QuotaCacheAddress = testQuotaContractAddress
	store := &rpcHistoryStore{rpcStubStore{epoch: 5, rules: rules}}
	pc, err := NewPaybackCache(store, 0)
	require.NoError(t, err)
	pc.PrepareForBlock(6, rules, time.Unix(104, 0))
	defer pc.FinishBlock()
	before := *pc.blkCtx

	db, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	// Both test contracts return uint256(2) for every call.
	returnTwo := common.FromHex("600260005260206000f3")
	db.SetCode(testQuotaContractAddress, returnTwo)
	db.SetCode(sfc.ContractAddress, returnTwo)
	evm := vm.NewEVM(vm.BlockContext{BlockNumber: big.NewInt(1)}, vm.TxContext{}, db, params.TestChainConfig, vm.Config{})

	got, err := pc.GetAvailablePaybackByAddressRPC(t.Context(), common.Address{1}, evm)
	require.NoError(t, err)
	// Half of the total stake earns half of 2 per second for the three-second epoch.
	require.Equal(t, big.NewInt(3), got)
	require.Equal(t, &before, pc.blkCtx)
	require.Empty(t, pc.StakesMap)
}
