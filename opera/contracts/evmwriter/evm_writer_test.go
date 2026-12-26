package evmwriter

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/opera/contracts/driver"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
)

func TestSign(t *testing.T) {
	require := require.New(t)

	require.Equal([]byte{0xe3, 0x04, 0x43, 0xbc}, setBalanceMethodID)
	require.Equal([]byte{0xd6, 0xa0, 0xc7, 0xaf}, copyCodeMethodID)
	require.Equal([]byte{0x07, 0x69, 0x0b, 0x2a}, swapCodeMethodID)
	require.Equal([]byte{0x39, 0xe5, 0x03, 0xab}, setStorageMethodID)
	require.Equal([]byte{0x79, 0xbe, 0xad, 0x38}, incNonceMethodID)

}

func newTestStateDB(t *testing.T) *state.StateDB {
	t.Helper()
	sdb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	return sdb
}

var (
	driverAddr = driver.ContractAddress
	origin     = common.HexToAddress("0x1111111111111111111111111111111111111111")
	otherAddr  = common.HexToAddress("0x2222222222222222222222222222222222222222")
	otherAddr2 = common.HexToAddress("0x3333333333333333333333333333333333333333")
	highGas    = uint64(1e8)
)

func padAddress(addr common.Address) []byte {
	padded := make([]byte, 32)
	copy(padded[12:], addr.Bytes())
	return padded
}

func padUint256(val *big.Int) []byte {
	b := val.Bytes()
	padded := make([]byte, 32)
	copy(padded[32-len(b):], b)
	return padded
}

func buildInput(methodID []byte, args ...[]byte) []byte {
	input := make([]byte, 0, 4+len(args)*32)
	input = append(input, methodID...)
	for _, arg := range args {
		input = append(input, arg...)
	}
	return input
}

func runPrecompile(stateDB vm.StateDB, originAddr common.Address, input []byte) ([]byte, uint64, error) {
	txCtx := vm.TxContext{Origin: originAddr, GasPrice: big.NewInt(1)}
	pc := PreCompiledContract{}
	return pc.Run(stateDB, vm.BlockContext{}, txCtx, driverAddr, input, highGas)
}

func TestRun_RejectsOrigin(t *testing.T) {
	one := padUint256(big.NewInt(1))
	for name, input := range map[string][]byte{
		"setBalance":      buildInput(setBalanceMethodID, padAddress(origin), one),
		"copyCode target": buildInput(copyCodeMethodID, padAddress(origin), padAddress(otherAddr)),
		"swapCode first":  buildInput(swapCodeMethodID, padAddress(origin), padAddress(otherAddr)),
		"swapCode second": buildInput(swapCodeMethodID, padAddress(otherAddr), padAddress(origin)),
		"setStorage":      buildInput(setStorageMethodID, padAddress(origin), one, one),
		"incNonce":        buildInput(incNonceMethodID, padAddress(origin), one),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runPrecompile(newTestStateDB(t), origin, input)
			require.ErrorIs(t, err, vm.ErrExecutionReverted)
		})
	}
}

func TestSetBalance_AllowsNonOriginAccount(t *testing.T) {
	sdb := newTestStateDB(t)
	input := buildInput(setBalanceMethodID, padAddress(otherAddr), padUint256(big.NewInt(100)))
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	require.Equal(t, big.NewInt(100), sdb.GetBalance(otherAddr))
}

func TestSetBalance_AllowsLargeSFCBalance(t *testing.T) {
	sdb := newTestStateDB(t)
	value := new(big.Int).Add(balanceWarningThreshold, big.NewInt(1))
	input := buildInput(setBalanceMethodID, padAddress(sfc.ContractAddress), padUint256(value))
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	require.Equal(t, value, sdb.GetBalance(sfc.ContractAddress))
}

func TestShouldWarnLargeBalance_ThresholdAndSFCExemption(t *testing.T) {
	below := new(big.Int).Sub(new(big.Int).Set(balanceWarningThreshold), big.NewInt(1))
	at := new(big.Int).Set(balanceWarningThreshold)
	above := new(big.Int).Add(new(big.Int).Set(balanceWarningThreshold), big.NewInt(1))

	require.False(t, shouldWarnLargeBalance(otherAddr, below))
	require.False(t, shouldWarnLargeBalance(otherAddr, at))
	require.True(t, shouldWarnLargeBalance(otherAddr, above))
	require.False(t, shouldWarnLargeBalance(sfc.ContractAddress, above))
}

func TestCopyCode_AllowsNonOriginTarget(t *testing.T) {
	sdb := newTestStateDB(t)
	code := []byte{0x60, 0x00}
	sdb.SetCode(otherAddr2, code)
	input := buildInput(copyCodeMethodID, padAddress(otherAddr), padAddress(otherAddr2))
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	require.Equal(t, code, sdb.GetCode(otherAddr))
}

func TestSwapCode_AllowsNonOriginAccounts(t *testing.T) {
	sdb := newTestStateDB(t)
	code1 := []byte{0x60, 0x01}
	code2 := []byte{0x60, 0x02}
	sdb.SetCode(otherAddr, code1)
	sdb.SetCode(otherAddr2, code2)
	input := buildInput(swapCodeMethodID, padAddress(otherAddr), padAddress(otherAddr2))
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	require.Equal(t, code2, sdb.GetCode(otherAddr))
	require.Equal(t, code1, sdb.GetCode(otherAddr2))
}

func TestSetStorage_AllowsNonOriginAccount(t *testing.T) {
	sdb := newTestStateDB(t)
	key := padUint256(big.NewInt(1))
	value := padUint256(big.NewInt(42))
	input := buildInput(setStorageMethodID, padAddress(otherAddr), key, value)
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	stored := sdb.GetState(otherAddr, common.BytesToHash(key))
	require.Equal(t, common.BytesToHash(value), stored)
}

func TestIncNonce_AllowsNonOriginAccount(t *testing.T) {
	sdb := newTestStateDB(t)
	input := buildInput(incNonceMethodID, padAddress(otherAddr), padUint256(big.NewInt(1)))
	_, _, err := runPrecompile(sdb, origin, input)
	require.NoError(t, err)
	require.Equal(t, uint64(1), sdb.GetNonce(otherAddr))
}

func TestRun_RejectsNonDriverCaller(t *testing.T) {
	sdb := newTestStateDB(t)
	input := buildInput(setBalanceMethodID, padAddress(otherAddr), padUint256(big.NewInt(100)))
	txCtx := vm.TxContext{Origin: origin, GasPrice: big.NewInt(1)}
	pc := PreCompiledContract{}
	_, _, err := pc.Run(sdb, vm.BlockContext{}, txCtx, otherAddr, input, highGas)
	require.ErrorIs(t, err, vm.ErrExecutionReverted)
}
