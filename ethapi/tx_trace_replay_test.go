package ethapi

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
)

// endlessBackend has a block with a call that never ends.
type endlessBackend struct {
	stubBackend
	block *evmcore.EvmBlock
	state *state.StateDB
	saved int
}

func (b *endlessBackend) ChainConfig() *params.ChainConfig { return params.TestChainConfig }
func (b *endlessBackend) CurrentBlock() *evmcore.EvmBlock  { return b.block }
func (b *endlessBackend) GetReceiptsByNumber(context.Context, rpc.BlockNumber) (types.Receipts, error) {
	return types.Receipts{{Status: types.ReceiptStatusSuccessful}}, nil
}
func (b *endlessBackend) StateAndHeaderByNumberOrHash(context.Context, rpc.BlockNumberOrHash) (*state.StateDB, *evmcore.EvmHeader, error) {
	return b.state.Copy(), nil, nil
}
func (b *endlessBackend) TxTraceSave(context.Context, common.Hash, []byte) error {
	b.saved++
	return nil
}
func (b *endlessBackend) BlockReplay(*evmcore.EvmBlock) (*BlockReplay, error) {
	blockContext := evmcore.NewEVMBlockContext(&b.block.EvmHeader, nil, nil)
	return &BlockReplay{
		Txs: []ReplayTx{{Tx: b.block.Transactions[0]}},
		Conditions: []ReplayConditions{{
			Context:       blockContext,
			NewStakeReads: func() func(common.Address, *vm.EVM) { return func(common.Address, *vm.EVM) {} },
		}},
	}, nil
}

// Every replayed transaction has a time limit, with or without a trace.
func TestReplayTimeout(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	contract := common.Address{1}
	tx, err := types.SignTx(types.NewTransaction(0, contract, new(big.Int), 1<<60, new(big.Int), nil),
		types.MakeSigner(params.TestChainConfig, big.NewInt(10)), key)
	require.NoError(t, err)
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	statedb.SetCode(contract, common.FromHex("5b600056")) // jumps to its start

	backend := &endlessBackend{state: statedb, block: evmcore.NewEvmBlock(&evmcore.EvmHeader{Number: big.NewInt(10)}, types.Transactions{tx})}
	api := &PublicTxTraceAPI{b: backend, txTimeout: 100 * time.Millisecond}
	receipts, err := backend.GetReceiptsByNumber(context.Background(), 10)
	require.NoError(t, err)
	for _, trace := range []bool{true, false} {
		_, err := api.replayBlock(context.Background(), backend.block, receipts, []bool{trace})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "timeout after 100ms")
	}

	// a request can also be cancelled while a transaction runs
	api.txTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err = api.traceBlock(ctx, backend.block, nil, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 30*time.Second)
	require.Zero(t, backend.saved)
}
