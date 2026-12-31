package drivercall

import (
	"math/big"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/genesis/gpos"
)

func TestAllFunctions_CalldataStartsWithMethodSelector(t *testing.T) {
	t.Run("SealEpochValidators", func(t *testing.T) {
		method, ok := sAbi.Methods["sealEpochValidators"]
		require.True(t, ok)
		for _, validators := range [][]idx.ValidatorID{{}, {1, 2, 3}} {
			data := SealEpochValidators(validators)
			require.Equal(t, method.ID, data[:4])
			require.Greater(t, len(data), 4, "the arguments are missing")
		}
	})

	t.Run("SealEpoch", func(t *testing.T) {
		metrics := []ValidatorEpochMetric{{
			Missed:          opera.BlocksMissed{},
			Uptime:          0,
			OriginatedTxFee: new(big.Int),
		}}
		method, ok := sAbi.Methods["sealEpoch"]
		require.True(t, ok)
		for _, m := range [][]ValidatorEpochMetric{{}, metrics} {
			data := SealEpoch(m)
			require.Equal(t, method.ID, data[:4])
			require.Greater(t, len(data), 4, "the arguments are missing")
		}
	})

	t.Run("SetGenesisValidator", func(t *testing.T) {
		v := gpos.Validator{
			ID:      1,
			Address: common.HexToAddress("0x01"),
			PubKey: validatorpk.PubKey{
				Raw:  make([]byte, 65),
				Type: validatorpk.Types.Secp256k1,
			},
		}
		data := SetGenesisValidator(v)
		method, ok := sAbi.Methods["setGenesisValidator"]
		require.True(t, ok)
		require.Equal(t, method.ID, data[:4])
		require.Greater(t, len(data), 4, "the arguments are missing")
	})

	t.Run("SetGenesisDelegation", func(t *testing.T) {
		d := Delegation{
			Address:            common.HexToAddress("0x01"),
			ValidatorID:        1,
			Stake:              new(big.Int),
			LockedStake:        new(big.Int),
			EarlyUnlockPenalty: new(big.Int),
			Rewards:            new(big.Int),
		}
		data := SetGenesisDelegation(d)
		method, ok := sAbi.Methods["setGenesisDelegation"]
		require.True(t, ok)
		require.Equal(t, method.ID, data[:4])
		require.Greater(t, len(data), 4, "the arguments are missing")
	})

	t.Run("DeactivateValidator", func(t *testing.T) {
		data := DeactivateValidator(1, 0)
		method, ok := sAbi.Methods["deactivateValidator"]
		require.True(t, ok)
		require.Equal(t, method.ID, data[:4])
		require.Greater(t, len(data), 4, "the arguments are missing")
	})
}
