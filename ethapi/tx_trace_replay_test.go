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
		// client.Call has no deadline of its own: a regression that makes the
		// server hang would make it block forever, and require.Less below would
		// never even run. CallContext's own context is what actually stops the
		// call if that happens, so the bound below can catch a hang instead of
		// just failing to run.
		callCtx, callCancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := client.CallContext(callCtx, &result, method, args...)
		callCancel()
		// The error message here is what actually proves the request's own
		// deadline fired; the bound below is only a guard against the call
		// hanging forever, so it stays generous instead of racing the real
		// timeout.
		require.ErrorContains(t, err, "exceeds the time limit for a request")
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

// countingCtx's Err returns a fixed error starting from its stopAt'th call (the
// first call is numbered 1), regardless of real elapsed time, so a test can make
// one specific check in the replay path see a cancelled context deterministically.
type countingCtx struct {
	context.Context
	calls  *int
	stopAt int
	err    error
}

func (c countingCtx) Err() error {
	*c.calls++
	if *c.calls >= c.stopAt {
		return c.err
	}
	return nil
}

// timeLimitBackend replays one ordinary, successful transaction through a
// single candidate, so its traceBlock call reaches every time-limit check in
// order, each exactly once: the per-transaction loop, the final root
// computation, accepting the candidate, comparing candidates, and saving.
type timeLimitBackend struct {
	stubBackend
	block    *evmcore.EvmBlock
	state    *state.StateDB
	receipts types.Receipts
	saved    int
}

func (b *timeLimitBackend) ChainConfig() *params.ChainConfig { return params.TestChainConfig }
func (b *timeLimitBackend) CurrentBlock() *evmcore.EvmBlock  { return b.block }
func (b *timeLimitBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return b.block, nil
}
func (b *timeLimitBackend) GetReceiptsByNumber(context.Context, rpc.BlockNumber) (types.Receipts, error) {
	return b.receipts, nil
}
func (b *timeLimitBackend) StateAndHeaderByNumberOrHash(context.Context, rpc.BlockNumberOrHash) (*state.StateDB, *evmcore.EvmHeader, error) {
	return b.state.Copy(), nil, nil
}
func (b *timeLimitBackend) TxTraceSave(context.Context, common.Hash, []byte) error {
	b.saved++
	return nil
}
func (b *timeLimitBackend) BlockReplay(*evmcore.EvmBlock) (*BlockReplay, error) {
	blockContext := evmcore.NewEVMBlockContext(&b.block.EvmHeader, nil, nil)
	var txs []ReplayTx
	for _, tx := range b.block.Transactions {
		txs = append(txs, ReplayTx{Tx: tx})
	}
	return &BlockReplay{
		Txs:        txs,
		Conditions: []ReplayConditions{{Context: blockContext, NewStakeReads: func() func(common.Address, *vm.EVM) { return func(common.Address, *vm.EVM) {} }}},
	}, nil
}

// A replay checks the request's time limit again before trusting a candidate's
// own result, before comparing candidates, and before saving a trace — not only
// at the start of each transaction — so a deadline that fires exactly at one of
// those later points still stops the request from doing needless work past it.
func TestReplayChecksTimeLimitAfterRunningACandidate(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	signer := types.MakeSigner(params.TestChainConfig, big.NewInt(10))
	tx, err := types.SignTx(types.NewTransaction(0, common.Address{1}, new(big.Int), 21000, new(big.Int), nil), signer, key)
	require.NoError(t, err)
	msg, err := evmcore.TxAsMessage(tx, signer, new(big.Int))
	require.NoError(t, err)
	header := &evmcore.EvmHeader{Number: big.NewInt(10)}

	newState := func() *state.StateDB {
		db, err := state.New(common.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
		require.NoError(t, err)
		return db
	}
	apply := func(db *state.StateDB) *evmcore.ExecutionResult {
		db.Prepare(tx.Hash(), 0)
		evm := vm.NewEVM(evmcore.NewEVMBlockContext(header, nil, nil), evmcore.NewEVMTxContext(msg), db, params.TestChainConfig, vm.Config{})
		result, err := evmcore.ApplyMessage(evm, msg, new(evmcore.GasPool).AddGas(21000), new(big.Int))
		require.NoError(t, err)
		require.NoError(t, result.Err)
		db.Finalise(true)
		return result
	}

	// run it once to learn the real result and root, the same way block
	// processing would have; the actual test backend gets a fresh, unmutated
	// copy of the initial state so the replay machinery computes this itself.
	refState := newState()
	result := apply(refState)
	root := refState.IntermediateRoot(true)
	receipts := types.Receipts{{Status: types.ReceiptStatusSuccessful, GasUsed: result.UsedGas}}
	block := evmcore.NewEvmBlock(&evmcore.EvmHeader{Number: big.NewInt(10), Root: root}, types.Transactions{tx})

	for _, test := range []struct {
		name    string
		stopAt  int
		wantErr string // empty: the call must still succeed, without saving
	}{
		{"before the final root computation", 2, "exceeds the time limit for a request"},
		{"before a candidate is accepted", 3, "exceeds the time limit for a request"},
		{"around the comparison", 4, "exceeds the time limit for a request"},
		{"before saving", 5, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			ctx := countingCtx{Context: context.Background(), calls: &calls, stopAt: test.stopAt, err: context.DeadlineExceeded}
			backend := &timeLimitBackend{state: newState(), block: block, receipts: receipts}
			traces, err := NewPublicTxTraceAPI(backend).traceBlock(ctx, backend.block, nil, nil)
			if test.wantErr != "" {
				require.ErrorContains(t, err, test.wantErr)
				require.Zero(t, backend.saved, "should not have saved a trace of a cancelled request")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, traces)
			require.Zero(t, backend.saved, "the request's own deadline passed exactly before the save")
		})
	}
}
