package evmcore

import (
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/payback"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
)

// minimalDummyChain implements DummyChain for state transition tests.
type minimalDummyChain struct{}

func (minimalDummyChain) GetHeader(_ common.Hash, _ uint64) *EvmHeader { return nil }

var (
	testSender   = common.HexToAddress("0x1111")
	testReceiver = common.HexToAddress("0x2222")
	testBalance  = big.NewInt(1e18)
	testCoinbase = common.HexToAddress("0xc0de")
)

// newTransitionTestEVM returns an EVM for block 1 with a base fee of 0, on a new state
// in which only testSender has a balance.
func newTransitionTestEVM(t *testing.T, cfg *params.ChainConfig, gasLimit uint64) (*vm.EVM, *state.StateDB) {
	t.Helper()
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	if err != nil {
		t.Fatal(err)
	}
	statedb.SetBalance(testSender, testBalance)
	header := &EvmHeader{Number: big.NewInt(1), GasLimit: gasLimit, BaseFee: big.NewInt(0), Coinbase: testCoinbase}
	return vm.NewEVM(NewEVMBlockContext(header, minimalDummyChain{}, nil), vm.TxContext{}, statedb, cfg, vm.Config{}), statedb
}

// transitionTestMessage returns a message from testSender with nonce 0, value 0 and a gas
// price of 1. A fake message skips the nonce, sender and gas cap checks.
func transitionTestMessage(to *common.Address, gasLimit uint64, data []byte, auths []types.SetCodeAuthorization, isFake bool) types.Message {
	one := big.NewInt(1)
	return types.NewMessageWithSetCodeAuthorizations(testSender, to, 0, new(big.Int), gasLimit, one, one, one, data, nil, auths, isFake)
}

func shanghaiTestChainConfig() *params.ChainConfig {
	cfg := *params.TestChainConfig
	cfg.HomesteadBlock = common.Big0
	cfg.IstanbulBlock = common.Big0
	cfg.BerlinBlock = common.Big0
	cfg.LondonBlock = common.Big0
	cfg.ShanghaiBlock = common.Big0
	cfg.CancunBlock = nil
	return &cfg
}

func pragueTestChainConfig() *params.ChainConfig {
	cfg := *shanghaiTestChainConfig()
	cfg.CancunBlock = common.Big0
	cfg.PragueBlock = common.Big0
	return &cfg
}

func vinuLatestEVMTestChainConfig(active bool) *params.ChainConfig {
	cfg := *pragueTestChainConfig()
	cfg.VinuBLSBlock = common.Big0
	if active {
		cfg.VinuLatestEVMBlock = common.Big0
	} else {
		cfg.VinuLatestEVMBlock = nil
	}
	return &cfg
}

func TestIntrinsicGasEIP3860AddsInitcodeWordCost(t *testing.T) {
	data := make([]byte, 33)

	preShanghai, err := IntrinsicGas(data, nil, nil, true, true, true, false)
	if err != nil {
		t.Fatal(err)
	}
	shanghai, err := IntrinsicGas(data, nil, nil, true, true, true, true)
	if err != nil {
		t.Fatal(err)
	}

	want := preShanghai + 2*params.InitCodeWordGas
	if shanghai != want {
		t.Fatalf("Shanghai intrinsic gas = %d, want %d", shanghai, want)
	}
}

func TestIntrinsicGasSetCodeAuthorizationCost(t *testing.T) {
	auths := []types.SetCodeAuthorization{
		{ChainID: big.NewInt(206), Address: common.Address{}, Nonce: 1, R: new(big.Int), S: new(big.Int)},
		{ChainID: big.NewInt(206), Address: common.Address{}, Nonce: 2, R: new(big.Int), S: new(big.Int)},
	}
	gas, err := IntrinsicGas(nil, nil, auths, false, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	want := params.TxGas + uint64(len(auths))*params.CallNewAccountGas
	if gas != want {
		t.Fatalf("intrinsic gas = %d, want %d", gas, want)
	}
}

func TestTransitionDbAppliesSetCodeAuthorization(t *testing.T) {
	const gasLimit = uint64(100_000)
	target := common.HexToAddress("0x3333")
	authorityKey, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	authority := crypto.PubkeyToAddress(authorityKey.PublicKey)
	cfg := pragueTestChainConfig()
	auth, err := types.SignSetCode(authorityKey, types.SetCodeAuthorization{
		ChainID: cfg.ChainID,
		Address: target,
		Nonce:   0,
	})
	if err != nil {
		t.Fatal(err)
	}

	evm, statedb := newTransitionTestEVM(t, cfg, gasLimit)
	msg := transitionTestMessage(&testReceiver, gasLimit, nil, []types.SetCodeAuthorization{auth}, true)
	if _, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil); err != nil {
		t.Fatalf("ApplyMessage: %v", err)
	}
	if got := statedb.GetNonce(authority); got != 1 {
		t.Fatalf("authority nonce = %d, want 1", got)
	}
	delegated, ok := types.ParseDelegation(statedb.GetCode(authority))
	if !ok {
		t.Fatalf("authority code is not a delegation designator: %x", statedb.GetCode(authority))
	}
	if delegated != target {
		t.Fatalf("delegation target = %s, want %s", delegated, target)
	}
}

func TestTransitionDbExecutesDelegatedAccountCode(t *testing.T) {
	const gasLimit = uint64(100_000)
	authority := common.HexToAddress("0x2222")
	target := common.HexToAddress("0x3333")

	evm, statedb := newTransitionTestEVM(t, pragueTestChainConfig(), gasLimit)
	statedb.SetCode(authority, types.AddressToDelegation(target))
	statedb.SetCode(target, []byte{
		byte(vm.PUSH1), 0x2a,
		byte(vm.PUSH1), 0x00,
		byte(vm.MSTORE),
		byte(vm.PUSH1), 0x20,
		byte(vm.PUSH1), 0x00,
		byte(vm.RETURN),
	})

	msg := transitionTestMessage(&authority, gasLimit, nil, nil, true)
	result, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil)
	if err != nil {
		t.Fatalf("ApplyMessage: %v", err)
	}
	if result.Err != nil {
		t.Fatalf("EVM error: %v", result.Err)
	}
	if len(result.ReturnData) != 32 || result.ReturnData[31] != 0x2a {
		t.Fatalf("return data = %x, want 32-byte 0x2a", result.ReturnData)
	}
}

func TestTransitionDbGatesDelegatedSenderByPrague(t *testing.T) {
	const gasLimit = uint64(50_000)
	target := common.HexToAddress("0x3333")

	for _, tt := range []struct {
		name      string
		cfg       *params.ChainConfig
		wantError error
	}{
		{name: "pre-prague", cfg: shanghaiTestChainConfig(), wantError: ErrSenderNoEOA},
		{name: "prague", cfg: pragueTestChainConfig()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			evm, statedb := newTransitionTestEVM(t, tt.cfg, gasLimit)
			statedb.SetCode(testSender, types.AddressToDelegation(target))
			msg := transitionTestMessage(&testReceiver, gasLimit, nil, nil, false)

			_, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil)
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("ApplyMessage error = %v, want %v", err, tt.wantError)
			}
		})
	}
}

func TestTransitionDbRejectsTransactionAboveVinuLatestEVMGasCap(t *testing.T) {
	gasLimit := params.MaxTxGasLimit + 1

	for _, tt := range []struct {
		name      string
		cfg       *params.ChainConfig
		wantError error
	}{
		{name: "pre-vinu-latest-evm", cfg: vinuLatestEVMTestChainConfig(false)},
		{name: "vinu-latest-evm", cfg: vinuLatestEVMTestChainConfig(true), wantError: ErrTxGasLimitExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			evm, _ := newTransitionTestEVM(t, tt.cfg, gasLimit)
			msg := transitionTestMessage(&testReceiver, gasLimit, nil, nil, false)

			_, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil)
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("ApplyMessage error = %v, want %v", err, tt.wantError)
			}
		})
	}
}

func TestStateProcessorSkipsOverCapTransactionInBlock(t *testing.T) {
	gasLimit := params.MaxTxGasLimit + 1
	cfg := vinuLatestEVMTestChainConfig(true)
	testKey, err := crypto.HexToECDSA("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291")
	if err != nil {
		t.Fatal(err)
	}
	sender := crypto.PubkeyToAddress(testKey.PublicKey)
	tx, err := types.SignTx(
		types.NewTransaction(0, common.Address{}, big.NewInt(0), gasLimit, big.NewInt(1), nil),
		types.LatestSigner(cfg),
		testKey,
	)
	if err != nil {
		t.Fatal(err)
	}

	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	if err != nil {
		t.Fatal(err)
	}
	statedb.SetBalance(sender, new(big.Int).SetUint64(gasLimit))

	block := NewEvmBlock(&EvmHeader{Number: big.NewInt(1), GasLimit: gasLimit, BaseFee: big.NewInt(0)}, types.Transactions{tx})
	processor := NewStateProcessor(cfg, minimalDummyChain{})
	paybackCache := &payback.PaybackCache{
		PaybackUsedMap: make(map[common.Address]*big.Int),
		StakesMap:      make(map[idx.Epoch]*payback.EpochStakes),
	}
	paybackCache.PrepareForBlock(0, opera.Rules{}, time.Unix(0, 0))
	defer paybackCache.FinishBlock()
	var usedGas uint64
	receipts, _, skipped, err := processor.Process(block, statedb, vm.Config{}, &usedGas, func(*types.Log, *state.StateDB) {}, paybackCache)
	if err != nil {
		t.Fatalf("Process error = %v, want nil with skipped tx", err)
	}
	if len(receipts) != 0 {
		t.Fatalf("receipts len = %d, want 0 for skipped over-cap tx", len(receipts))
	}
	if len(skipped) != 1 || skipped[0] != 0 {
		t.Fatalf("skipped = %v, want [0]", skipped)
	}
}

func TestTransitionDbRejectsOverUint256AuthorizationScalar(t *testing.T) {
	const gasLimit = uint64(100_000)
	tooBig := new(big.Int).Lsh(big.NewInt(1), 256)

	evm, _ := newTransitionTestEVM(t, pragueTestChainConfig(), gasLimit)
	auth := types.SetCodeAuthorization{ChainID: tooBig, R: big.NewInt(1), S: big.NewInt(1)}
	msg := transitionTestMessage(&testReceiver, gasLimit, nil, []types.SetCodeAuthorization{auth}, false)

	_, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil)
	if !errors.Is(err, types.ErrAuthorizationValueOverflow) {
		t.Fatalf("ApplyMessage error = %v, want %v", err, types.ErrAuthorizationValueOverflow)
	}
}

// TestTransitionDbRejectedCreationChangesNothing checks that a contract creation that
// fails before execution takes no gas from the sender or the block.
func TestTransitionDbRejectedCreationChangesNothing(t *testing.T) {
	initcode := make([]byte, 33)
	preShanghaiGas, err := IntrinsicGas(initcode, nil, nil, true, true, true, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name      string
		initcode  []byte
		gasLimit  uint64
		wantError error
	}{
		{"oversized initcode", make([]byte, params.MaxInitCodeSize+1), 1_000_000, ErrMaxInitCodeSizeExceeded},
		{"no gas for the initcode words", initcode, preShanghaiGas, ErrIntrinsicGas},
	} {
		t.Run(tt.name, func(t *testing.T) {
			evm, statedb := newTransitionTestEVM(t, shanghaiTestChainConfig(), tt.gasLimit)
			gp := new(GasPool).AddGas(tt.gasLimit)

			_, err := ApplyMessage(evm, transitionTestMessage(nil, tt.gasLimit, tt.initcode, nil, true), gp, nil)
			if !errors.Is(err, tt.wantError) {
				t.Fatalf("ApplyMessage error = %v, want %v", err, tt.wantError)
			}
			if got := statedb.GetBalance(testSender); got.Cmp(testBalance) != 0 {
				t.Fatalf("sender balance = %v, want %v", got, testBalance)
			}
			if got := gp.Gas(); got != tt.gasLimit {
				t.Fatalf("gas pool = %d, want %d", got, tt.gasLimit)
			}
		})
	}
}

func TestTransitionDbShanghaiWarmsCoinbase(t *testing.T) {
	const gasLimit = uint64(100_000)
	evm, statedb := newTransitionTestEVM(t, shanghaiTestChainConfig(), gasLimit)
	msg := transitionTestMessage(&testReceiver, gasLimit, nil, nil, true)

	if _, err := ApplyMessage(evm, msg, new(GasPool).AddGas(gasLimit), nil); err != nil {
		t.Fatalf("ApplyMessage: %v", err)
	}
	if !statedb.AddressInAccessList(testCoinbase) {
		t.Fatalf("coinbase %s was not warmed under Shanghai rules", testCoinbase)
	}
}

// TestFeeRefundBoundaries checks that the fee refund is the fee or the available quota,
// whichever is smaller. The header has no BaseFeeFloor, so the congestion guard is off.
func TestFeeRefundBoundaries(t *testing.T) {
	const (
		gasPrice = 2
		fee      = int64(params.TxGas) * gasPrice
	)

	for _, tc := range []struct {
		name           string
		availableQuota *big.Int
		wantRefund     int64
	}{
		{"nil quota (pre-Podgorica)", nil, 0},
		{"zero quota", big.NewInt(0), 0},
		{"quota < fee (partial refund)", big.NewInt(10000), 10000},
		{"quota == fee (exact refund)", big.NewInt(fee), fee},
		{"quota > fee (full refund)", big.NewInt(fee * 2), fee},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evm, _ := newTransitionTestEVM(t, params.TestChainConfig, params.TxGas)
			msg := types.NewMessage(testSender, &testReceiver, 0, new(big.Int), params.TxGas, big.NewInt(gasPrice), nil, nil, nil, nil, true)

			result, err := ApplyMessage(evm, msg, new(GasPool).AddGas(params.TxGas), tc.availableQuota)
			if err != nil {
				t.Fatalf("ApplyMessage: %v", err)
			}

			got := result.FeeRefund
			if got == nil {
				got = new(big.Int)
			}
			if want := big.NewInt(tc.wantRefund); got.Cmp(want) != 0 {
				t.Errorf("FeeRefund = %s, want %s", got, want)
			}
		})
	}
}
