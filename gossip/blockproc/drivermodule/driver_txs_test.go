package drivermodule

import (
	"fmt"
	"math"
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/inter/pos"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/driver"
	"github.com/Fantom-foundation/go-opera/opera/contracts/driver/drivercall"
	"github.com/Fantom-foundation/go-opera/opera/contracts/driver/driverpos"
)

func newTestStateDB() *state.StateDB {
	db := rawdb.NewMemoryDatabase()
	statedb, _ := state.New(common.Hash{}, state.NewDatabase(db), nil)
	return statedb
}

func newTestListener(rules opera.Rules) (*DriverTxListener, *state.StateDB) {
	statedb := newTestStateDB()
	validators := pos.EqualWeightValidators([]idx.ValidatorID{1}, 100)
	bs := iblockproc.BlockState{
		ValidatorStates: []iblockproc.ValidatorBlockState{
			{Originated: new(big.Int)},
		},
	}
	es := iblockproc.EpochState{
		Validators: validators,
		Rules:      rules,
	}
	var minGasPrice *big.Int
	if rules.Economy.MinGasPrice != nil {
		minGasPrice = new(big.Int).Set(rules.Economy.MinGasPrice)
	}
	return &DriverTxListener{
		es:               es,
		bs:               bs,
		statedb:          statedb,
		blockMinGasPrice: minGasPrice,
	}, statedb
}

func legacyTx(gasPrice *big.Int, gasLimit uint64) *types.Transaction {
	return types.NewTransaction(0, common.HexToAddress("0x1"), common.Big0, gasLimit, gasPrice, nil)
}

func eip1559Tx(gasTipCap, gasFeeCap *big.Int, gasLimit uint64) *types.Transaction {
	to := common.HexToAddress("0x1")
	return types.NewTx(&types.DynamicFeeTx{
		ChainID:   big.NewInt(206),
		Nonce:     0,
		GasTipCap: gasTipCap,
		GasFeeCap: gasFeeCap,
		Gas:       gasLimit,
		To:        &to,
		Value:     common.Big0,
	})
}

func originated(l *DriverTxListener) *big.Int {
	return l.bs.ValidatorStates[0].Originated
}

func TestOnNewReceipt(t *testing.T) {
	const gasUsed, gasLimit = 21000, 100000
	gwei := big.NewInt(1e9)

	for _, tc := range []struct {
		name           string
		london, sfcV2  bool
		minGasPrice    *big.Int
		tx             *types.Transaction
		refund         *big.Int
		originator     idx.ValidatorID
		wantOriginated int64 // fee - refund - burn, at least 0
		wantBurn       int64 // with London and SfcV2, 30% of gasUsed * minGasPrice, at most what the refund leaves
	}{
		{"legacy tx without SfcV2", true, false, gwei, legacyTx(big.NewInt(2e9), gasLimit), nil, 1, 42000e9, 0},
		{"EIP-1559 tx without SfcV2", true, false, gwei, eip1559Tx(gwei, big.NewInt(2e9), gasLimit), nil, 1, 42000e9, 0},
		{"SfcV2 without London", false, true, gwei, legacyTx(big.NewInt(2e9), gasLimit), nil, 1, 42000e9, 0},
		{"legacy tx", true, true, gwei, legacyTx(gwei, gasLimit), nil, 1, 14700e9, 6300e9},
		{"EIP-1559 tx", true, true, gwei, eip1559Tx(gwei, big.NewInt(2e9), gasLimit), nil, 1, 35700e9, 6300e9},
		{"EIP-1559 tx below its fee cap", true, true, gwei, eip1559Tx(new(big.Int), big.NewInt(5e9), gasLimit), nil, 1, 14700e9, 6300e9},
		{"refund", true, true, gwei, eip1559Tx(new(big.Int), gwei, gasLimit), big.NewInt(10000e9), 1, 4700e9, 6300e9},
		{"burn capped to what the refund leaves", true, true, gwei, eip1559Tx(new(big.Int), gwei, gasLimit), big.NewInt(21000e9 - 100), 1, 0, 100},
		{"refund above the fee", true, true, gwei, legacyTx(gwei, gasLimit), big.NewInt(100000e9), 1, 0, 0},
		{"refund above the fee without SfcV2", true, false, gwei, legacyTx(gwei, gasLimit), big.NewInt(100000e9), 1, 0, 0},
		{"zero MinGasPrice", true, true, new(big.Int), legacyTx(gwei, gasLimit), nil, 1, 21000e9, 0},
		{"nil MinGasPrice", true, true, nil, legacyTx(gwei, gasLimit), nil, 1, 21000e9, 0},
		{"no originator", true, true, gwei, legacyTx(gwei, gasLimit), nil, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, statedb := newTestListener(opera.Rules{
				Upgrades: opera.Upgrades{Berlin: true, London: tc.london, Llr: true, SfcV2: tc.sfcV2},
				Economy:  opera.EconomyRules{MinGasPrice: tc.minGasPrice},
			})

			l.OnNewReceipt(tc.tx, &types.Receipt{GasUsed: gasUsed, FeeRefund: tc.refund}, tc.originator)

			require.Equal(t, tc.wantOriginated, originated(l).Int64())
			require.Equal(t, tc.wantBurn, statedb.GetBalance(common.Address{}).Int64())
		})
	}
}

func TestOnNewReceipt_MultipleReceipts_Accumulate(t *testing.T) {
	l, statedb := newTestListener(opera.Rules{
		Upgrades: opera.Upgrades{Berlin: true, London: true, Llr: true, SfcV2: true},
		Economy:  opera.EconomyRules{MinGasPrice: big.NewInt(1e9)},
	})

	tx := eip1559Tx(big.NewInt(1e9), big.NewInt(2e9), 100000)
	l.OnNewReceipt(tx, &types.Receipt{GasUsed: 21000}, 1) // 35700e9, burns 6300e9
	l.OnNewReceipt(tx, &types.Receipt{GasUsed: 42000}, 1) // 71400e9, burns 12600e9

	require.Equal(t, big.NewInt(107100e9), originated(l))
	require.Equal(t, big.NewInt(18900e9), statedb.GetBalance(common.Address{}))
	require.Equal(t, uint64(79000+58000), l.bs.ValidatorStates[0].DirtyGasRefund) // unused gas of both txs
}

// TestPopInternalTxs_CheaterFee checks that an epoch's cheaters get no tx fees since
// Elemont, and that DriverTxTransactor sends the validator IDs when the epoch is sealed.
func TestPopInternalTxs_CheaterFee(t *testing.T) {
	const cheater, honest idx.ValidatorID = 1, 2
	validators := pos.EqualWeightValidators([]idx.ValidatorID{cheater, honest}, 100)
	block := iblockproc.BlockCtx{Idx: 100, Time: 1000000000}

	for _, elemont := range []bool{false, true} {
		t.Run(fmt.Sprintf("elemont=%v", elemont), func(t *testing.T) {
			bs := iblockproc.BlockState{
				ValidatorStates: make([]iblockproc.ValidatorBlockState, 2),
				EpochCheaters:   []idx.ValidatorID{cheater},
				CheatersWritten: 1,
			}
			bs.ValidatorStates[validators.GetIdx(cheater)].Originated = big.NewInt(1000)
			bs.ValidatorStates[validators.GetIdx(honest)].Originated = big.NewInt(2000)
			es := iblockproc.EpochState{
				Validators: validators,
				Rules: opera.Rules{
					Upgrades: opera.Upgrades{Elemont: elemont},
					Economy:  opera.EconomyRules{BlockMissedSlack: 10},
				},
			}

			missed := opera.BlocksMissed{BlocksNum: block.Idx, Period: block.Time}
			want := make([]drivercall.ValidatorEpochMetric, 2)
			want[validators.GetIdx(cheater)] = drivercall.ValidatorEpochMetric{Missed: missed, OriginatedTxFee: big.NewInt(1000)}
			want[validators.GetIdx(honest)] = drivercall.ValidatorEpochMetric{Missed: missed, OriginatedTxFee: big.NewInt(2000)}
			if elemont {
				want[validators.GetIdx(cheater)].OriginatedTxFee = new(big.Int)
			}

			txs := NewDriverTxPreTransactor().PopInternalTxs(block, bs, es, true, newTestStateDB())
			require.Len(t, txs, 1)
			require.Equal(t, drivercall.SealEpoch(want), txs[0].Data())

			txs = NewDriverTxTransactor().PopInternalTxs(block, bs, es, true, newTestStateDB())
			require.Len(t, txs, 1)
			require.Equal(t, drivercall.SealEpochValidators(validators.SortedIDs()), txs[0].Data())
		})
	}
}

func TestAdvanceEpochs_OverflowCappedCorrectly(t *testing.T) {
	l, _ := newTestListener(opera.Rules{Upgrades: opera.Upgrades{Elemont: true}})
	l.bs.AdvanceEpochs = 1

	// Added to the 1 above without a cap, this would wrap an idx.Epoch to 0.
	l.OnNewLog(&types.Log{
		Address: driver.ContractAddress,
		Topics:  []common.Hash{driverpos.Topics.AdvanceEpochs},
		Data:    common.BigToHash(big.NewInt(math.MaxUint32)).Bytes(),
	})

	require.Equal(t, idx.Epoch(maxAdvanceEpochs), l.bs.AdvanceEpochs)
}
