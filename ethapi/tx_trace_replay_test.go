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
	reads int  // how many transactions made their stake reads
	skip  bool // the block skipped its transactions
}

func (b *endlessBackend) ChainConfig() *params.ChainConfig { return params.TestChainConfig }
func (b *endlessBackend) CurrentBlock() *evmcore.EvmBlock  { return b.block }
func (b *endlessBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return b.block, nil
}
func (b *endlessBackend) GetReceiptsByNumber(context.Context, rpc.BlockNumber) (types.Receipts, error) {
	var receipts types.Receipts
	for range b.block.Transactions {
		receipts = append(receipts, &types.Receipt{Status: types.ReceiptStatusSuccessful})
	}
	return receipts, nil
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
	var txs []ReplayTx
	for _, tx := range b.block.Transactions {
		txs = append(txs, ReplayTx{Tx: tx, Skipped: b.skip})
	}
	return &BlockReplay{
		Txs: txs,
		Conditions: []ReplayConditions{{
			Context:       blockContext,
			NewStakeReads: func() func(common.Address, *vm.EVM) { return func(common.Address, *vm.EVM) { b.reads++ } },
		}},
	}, nil
}

// A replay ends with its request, also in the middle of a transaction.
func TestReplayEndsWithRequest(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	contract := common.Address{1}
	tx, err := types.SignTx(types.NewTransaction(0, contract, new(big.Int), 1<<60, new(big.Int), nil),
		types.MakeSigner(params.TestChainConfig, big.NewInt(10)), key)
	require.NoError(t, err)
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	statedb.SetCode(contract, common.FromHex("5b600056")) // jumps to its start
	backend := &endlessBackend{state: statedb, block: evmcore.NewEvmBlock(&evmcore.EvmHeader{Number: big.NewInt(10)}, types.Transactions{tx, tx, tx})}
	api := NewPublicTxTraceAPI(backend)

	receipts, err := backend.GetReceiptsByNumber(context.Background(), 10)
	require.NoError(t, err)
	for _, trace := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, err := api.replayBlock(ctx, backend.block, receipts, []bool{trace, trace, trace})
		cancel()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "the replay of block 10 exceeds the time limit for a request")
	}

	// a request that has ended starts no transaction
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	backend.reads = 0
	_, err = api.replayBlock(ctx, backend.block, receipts, make([]bool, 3))
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, backend.reads)

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err = api.traceBlock(ctx, backend.block, nil, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 30*time.Second)

	// the RPC server has one limit for the whole request, not for each transaction
	server := rpc.NewServer()
	defer server.Stop()
	require.NoError(t, server.RegisterName("trace", api))
	client := rpc.DialInProc(server)
	defer client.Close()
	for method, args := range map[string][]interface{}{
		"trace_block":  {"0xa"},
		"trace_filter": {map[string]interface{}{"fromBlock": "0xa", "toBlock": "0xa"}},
	} {
		start = time.Now()
		var result interface{}
		require.ErrorContains(t, client.Call(&result, method, args...), "exceeds the time limit for a request")
		// The error message above is what actually proves the request's own
		// deadline fired; this bound is only a guard against the call hanging
		// forever, so it stays generous instead of racing the real timeout.
		require.Less(t, time.Since(start), 30*time.Second, "the call should have ended, not hung")
	}
	require.Zero(t, backend.saved)
}

// A transaction that the block skipped must fail in the replay too.
func TestReplayOfSkippedTransaction(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	statedb, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	require.NoError(t, err)
	for nonce, message := range map[uint64]string{
		0: "the block skipped it",
		1: "has state root", // it fails, but this block has no state root
	} {
		tx, err := types.SignTx(types.NewTransaction(nonce, common.Address{1}, new(big.Int), 21000, new(big.Int), nil),
			types.MakeSigner(params.TestChainConfig, big.NewInt(10)), key)
		require.NoError(t, err)
		backend := &endlessBackend{state: statedb, skip: true,
			block: evmcore.NewEvmBlock(&evmcore.EvmHeader{Number: big.NewInt(10)}, types.Transactions{tx})}
		_, err = NewPublicTxTraceAPI(backend).replayBlock(context.Background(), backend.block, nil, nil)
		require.ErrorIs(t, err, errReplayMismatch)
		require.ErrorContains(t, err, message)
	}
}
