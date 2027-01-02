package gossip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/eventcheck/basiccheck"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/gossip/contract/sfc100"
	"github.com/Fantom-foundation/go-opera/gossip/txtrace"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/logger"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/driver"
	"github.com/Fantom-foundation/go-opera/opera/contracts/driverauth"
	"github.com/Fantom-foundation/go-opera/opera/contracts/evmwriter"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
	optrace "github.com/Fantom-foundation/go-opera/txtrace"
	"github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/utils/signers/gsignercache"
	"github.com/Fantom-foundation/go-opera/utils/signers/internaltx"
)

func newTraceStore() *txtrace.Store { return txtrace.NewStore(memorydb.New()) }

// callTx calls a contract from the first validator's account, without data.
func callTx(t *testing.T, env *testEnv, contract common.Address) *types.Transaction {
	return callTxWithGas(t, env, contract, 100000)
}

func callTxWithGas(t *testing.T, env *testEnv, contract common.Address, gas uint64) *types.Transaction {
	opts := env.Pay(1)
	tx, err := opts.Signer(opts.From, types.NewTransaction(opts.Nonce.Uint64(), contract, common.Big0, gas, opts.GasPrice, nil))
	require.NoError(t, err)
	return tx
}

// dynamicFeeCallTx is a type-2 transaction that pays the base fee and a tip.
func dynamicFeeCallTx(t *testing.T, env *testEnv, contract common.Address) *types.Transaction {
	opts := env.Pay(1)
	tx, err := types.SignNewTx(env.privateKey(1), env.EthAPI.signer, &types.DynamicFeeTx{
		ChainID: env.store.GetEvmChainConfig().ChainID, Nonce: opts.Nonce.Uint64(), To: &contract, Gas: 100000,
		GasTipCap: opts.GasPrice, GasFeeCap: new(big.Int).Mul(opts.GasPrice, big.NewInt(10)), Value: new(big.Int),
	})
	require.NoError(t, err)
	return tx
}

// delegateTx sends one coin to the SFC contract.
func delegateTx(t *testing.T, env *testEnv) *types.Transaction {
	return delegateTxWithGas(t, env, 1000000)
}

func delegateTxWithGas(t *testing.T, env *testEnv, gas uint64) *types.Transaction {
	contract, err := sfc100.NewContract(sfc.ContractAddress, env)
	require.NoError(t, err)
	opts := env.Pay(1, utils.ToVC(1))
	opts.GasLimit = gas
	tx, err := contract.Delegate(opts, common.Big1)
	require.NoError(t, err)
	return tx
}

// replayBackend changes what a replay compares its results with.
type replayBackend struct {
	*EthAPIBackend
	changeReceipts func(types.Receipts)
	changeBlock    func(*evmcore.EvmBlock)
	onState        func()
}

func (b *replayBackend) StateAndHeaderByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*state.StateDB, *evmcore.EvmHeader, error) {
	if b.onState != nil {
		b.onState()
	}
	return b.EthAPIBackend.StateAndHeaderByNumberOrHash(ctx, number)
}

func (b *replayBackend) GetReceiptsByNumber(ctx context.Context, number rpc.BlockNumber) (types.Receipts, error) {
	receipts, err := b.EthAPIBackend.GetReceiptsByNumber(ctx, number)
	if err != nil || b.changeReceipts == nil {
		return receipts, err
	}
	copies := make(types.Receipts, len(receipts))
	for i, receipt := range receipts {
		copied := *receipt
		copies[i] = &copied
	}
	b.changeReceipts(copies)
	return copies, nil
}

func (b *replayBackend) BlockByNumber(ctx context.Context, number rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	block, err := b.EthAPIBackend.BlockByNumber(ctx, number)
	if err != nil || b.changeBlock == nil {
		return block, err
	}
	copied := *block
	b.changeBlock(&copied)
	return &copied, nil
}

// replayEnv is a network whose fees are refunded, with some contracts.
type replayEnv struct {
	*testEnv
	reader      common.Address // returns the balance of its caller
	reverter    common.Address // always reverts
	stakeReader common.Address // reads the total stake of the SFC contract
	blockReader common.Address // returns the gas limit, the base fee and the gas price
	baseFeeLog  common.Address // logs the base fee, instead of returning it
	looper      common.Address // uses all gas
	caller      common.Address // passes the base fee to a call that ignores it
}

func newReplayEnv(t *testing.T) *replayEnv {
	logger.SetTestMode(t)
	env := &replayEnv{testEnv: newTestEnv(2, 1)}
	t.Cleanup(env.Close)
	firstEpoch := env.store.GetEpoch()

	// deployed first, so caller's own code below can call it by address
	var ignorer common.Address
	{
		receipts, err := env.ApplyTxs(time.Second, env.Contract(1, common.Big0, "0x600180600b6000396000f3"+"00"))
		require.NoError(t, err)
		require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].Status)
		ignorer = receipts[0].ContractAddress
	}

	var payback common.Address
	for _, contract := range []struct {
		address *common.Address
		code    string
	}{
		{&payback, "0x6c600160541b60005260206000f3600052600d6013f3"}, // returns 2**84
		{&env.reader, "0x69333160005260206000f3600052600a6016f3"},
		{&env.reverter, "0x6460006000fd6000526005601bf3"},
		{&env.stakeReader, "0x602880600b6000396000f3" + "638b0e9f3f600052600060006004601c73" + sfc.ContractAddress.Hex()[2:] + "5afa00"},
		{&env.blockReader, "0x601180600b6000396000f3" + "45600052486020523a60405260606000f3"},
		{&env.baseFeeLog, "0x600a80600b6000396000f3" + "4860005260206000a000"},
		{&env.looper, "0x600480600b6000396000f3" + "5b600056"},
		// stores BASEFEE in memory and calls ignorer with it as the only input,
		// so nothing in its receipt, logs or state depends on its value
		{&env.caller, "0x602680600b6000396000f3" + "486000526000600060206000600073" + ignorer.Hex()[2:] + "5af100"},
	} {
		receipts, err := env.ApplyTxs(time.Second, env.Contract(1, common.Big0, contract.code))
		require.NoError(t, err)
		require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].Status)
		*contract.address = receipts[0].ContractAddress
	}

	// read the payback stakes from the first contract, so that fees are refunded
	env.changeRules(func(rules *opera.Rules) { rules.Economy.QuotaCacheAddress = payback })
	// and record an epoch before the first one, which lasted 1000 seconds
	// relative to the first epoch: the setup above can seal an epoch, and
	// overwriting a real epoch's history makes later block votes invalid
	bs, es := env.store.GetHistoryBlockEpochState(firstEpoch)
	require.NotNil(t, es)
	es.Epoch--
	es.EpochStart = es.PrevEpochStart + inter.Timestamp(1000*time.Second)
	env.store.SetHistoryBlockEpochState(es.Epoch, *bs, *es)
	return env
}

// changeRules changes the rules of the current epoch.
func (env *replayEnv) changeRules(change func(*opera.Rules)) {
	bs, es := env.store.GetBlockState(), env.store.GetEpochState()
	change(&es.Rules)
	env.store.SetBlockEpochState(bs, es)
	first, started := env.store.GetHistoryBlockEpochState(es.Epoch)
	change(&started.Rules)
	env.store.SetHistoryBlockEpochState(es.Epoch, *first, *started)
}

// emitEmpty emits events without transactions, so that all earlier ones are
// confirmed.
func (env *replayEnv) emitEmpty(t *testing.T) {
	events := 0
	require.NoError(t, env.EmitUntil(func() bool { events++; return events > 4 }))
}

// processBlock applies the transactions in one block, and returns the traces
// that the node saved while it processed the block.
func (env *replayEnv) processBlock(t *testing.T, spent time.Duration, txs ...*types.Transaction) (*evmcore.EvmBlock, *txtrace.Store) {
	env.store.txtraceStore = newTraceStore()
	env.emitEmpty(t)
	receipts, err := env.ApplyTxs(spent, txs...)
	require.NoError(t, err)
	require.Len(t, receipts, len(txs))
	block := env.block(t, idx.Block(receipts[0].BlockNumber.Uint64()))

	external := 0
	for _, tx := range block.Transactions {
		if !internaltx.IsInternal(tx) {
			external++
		}
	}
	require.Equal(t, len(txs), external, "all transactions must be in one block")
	return block, env.store.txtraceStore
}

// processEvents puts the transactions of each list in an event of its own, one
// after the other. It returns the block with the last transaction.
func (env *replayEnv) processEvents(t *testing.T, spent time.Duration, events ...types.Transactions) (*evmcore.EvmBlock, *txtrace.Store) {
	env.store.txtraceStore = newTraceStore()
	env.emitEmpty(t)
	env.t = env.t.Add(spent)
	first, from := idx.Event(0), env.store.GetLatestBlockIndex()
	env.callback.buildEvent = func(e *inter.MutableEventPayload) {
		if first == 0 {
			first = e.Seq()
		}
		if i := int(e.Seq() - first); i < len(events) {
			e.SetTxs(events[i])
		}
	}
	defer func() { env.callback.buildEvent = nil }()

	list := events[len(events)-1]
	last := list[len(list)-1].Hash()
	var res *evmcore.EvmBlock
	require.NoError(t, env.EmitUntil(func() bool {
		for ; res == nil && from <= env.store.GetLatestBlockIndex(); from++ {
			block := env.block(t, from)
			if n := len(block.Transactions); n != 0 && block.Transactions[n-1].Hash() == last {
				res = block
			}
		}
		return res != nil
	}))
	return res, env.store.txtraceStore
}

func (env *testEnv) block(t *testing.T, number idx.Block) *evmcore.EvmBlock {
	block, err := env.EthAPI.BlockByNumber(context.Background(), rpc.BlockNumber(number))
	require.NoError(t, err)
	require.NotNil(t, block)
	return block
}

// forgetBlock replaces the block that processing left in the cache with one as
// it is read from the database.
func (env *testEnv) forgetBlock(block *evmcore.EvmBlock) {
	header := env.EthAPI.state.GetHeader(common.Hash{}, block.NumberU64())
	env.store.evm.SetCachedEvmBlock(idx.Block(block.NumberU64()), evmcore.NewEvmBlock(header, block.Transactions))
}

// countReplays returns a backend that counts the replays of blocks.
func countReplays(env *testEnv) (*replayBackend, *int) {
	count := new(int)
	return &replayBackend{EthAPIBackend: env.EthAPI, onState: func() { *count++ }}, count
}

// setUpgrades records these upgrades instead of those that the network had.
func setUpgrades(env *testEnv, heights ...opera.UpgradeHeight) {
	env.store.cache.UpgradeHeights.Store(heights)
}

func numberOf(block *evmcore.EvmBlock) rpc.BlockNumberOrHash {
	return rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(block.NumberU64()))
}

// requireSameTraces replays the block, and compares the returned and the saved
// traces with those from block processing.
func requireSameTraces(t *testing.T, env *testEnv, block *evmcore.EvmBlock, processed *txtrace.Store) {
	requireSameTracesAfter(t, 1, env, block, processed)
}

// requireSameTracesAfter also checks how many replays each request needs.
func requireSameTracesAfter(t *testing.T, wantReplays int, env *testEnv, block *evmcore.EvmBlock, processed *txtrace.Store) {
	ctx := context.Background()
	backend, replays := countReplays(env)
	api := ethapi.NewPublicTxTraceAPI(backend)
	check := func(tx *types.Transaction, returned []optrace.ActionTrace) {
		want, err := processed.GetTx(tx.Hash())
		require.NoError(t, err)
		require.NotEmpty(t, want)
		got, err := env.store.txtraceStore.GetTx(tx.Hash())
		require.NoError(t, err)
		result, err := json.Marshal(returned)
		require.NoError(t, err)
		require.JSONEq(t, string(result), string(got), "saved and returned traces")
		require.JSONEq(t, string(want), string(got))
	}
	for _, source := range []string{"cached block", "stored block"} {
		if source == "stored block" {
			env.forgetBlock(block)
		}
		env.store.txtraceStore, *replays = newTraceStore(), 0
		all, err := api.Block(ctx, numberOf(block))
		require.NoError(t, err, source)
		require.Equal(t, wantReplays, *replays, source)
		traces := make(map[common.Hash][]optrace.ActionTrace)
		for _, trace := range *all {
			traces[trace.TransactionHash] = append(traces[trace.TransactionHash], trace)
		}
		require.Len(t, traces, len(block.Transactions))
		for _, tx := range block.Transactions {
			check(tx, traces[tx.Hash()])
		}
		for _, tx := range block.Transactions {
			env.store.txtraceStore, *replays = newTraceStore(), 0
			single, err := api.Transaction(ctx, tx.Hash())
			require.NoError(t, err, source)
			require.Equal(t, wantReplays, *replays, source)
			check(tx, *single)
			singleJSON, err := json.Marshal(single)
			require.NoError(t, err)
			allJSON, err := json.Marshal(traces[tx.Hash()])
			require.NoError(t, err)
			require.JSONEq(t, string(allJSON), string(singleJSON), "trace_transaction and trace_block")
		}
	}
}

// requireNoTraces checks that no replay of the block returns or saves a trace.
func requireNoTraces(t *testing.T, env *testEnv, backend ethapi.Backend, block *evmcore.EvmBlock, message string) {
	ctx, number := context.Background(), numberOf(block)
	api := ethapi.NewPublicTxTraceAPI(backend)
	calls := []func() (*[]optrace.ActionTrace, error){
		func() (*[]optrace.ActionTrace, error) { return api.Block(ctx, number) },
		func() (*[]optrace.ActionTrace, error) {
			return api.Filter(ctx, ethapi.FilterArgs{FromBlock: &number, ToBlock: &number})
		},
		func() (*[]optrace.ActionTrace, error) {
			return api.Filter(ctx, ethapi.FilterArgs{FromBlock: &number, ToBlock: &number, Count: 1})
		},
	}
	for _, tx := range block.Transactions {
		h := tx.Hash()
		calls = append(calls,
			func() (*[]optrace.ActionTrace, error) { return api.Transaction(ctx, h) },
			func() (*[]optrace.ActionTrace, error) { return api.Get(ctx, h, nil) })
	}
	for i, call := range calls {
		db := memorydb.New()
		env.store.txtraceStore = txtrace.NewStore(db)
		traces, err := call()
		require.ErrorContains(t, err, message, "call %d", i)
		require.Nil(t, traces)
		it := db.NewIterator(nil, nil)
		require.False(t, it.Next(), "call %d saved a trace", i)
		it.Release()
	}
}

// Replays must give the same traces as block processing.
func TestTraceReplaysMatchBlockProcessing(t *testing.T) {
	for _, test := range []struct {
		name  string
		spent time.Duration
		txs   func(t *testing.T, env *replayEnv) []*types.Transaction
		check func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts)
	}{
		{"calls", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reverter), callTx(t, env.testEnv, env.reader), callTx(t, env.testEnv, env.looper),
			}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			for i, status := range []uint64{1, 0, 1, 0} {
				require.Equal(t, status, receipts[i].Status)
				require.Positive(t, receipts[i].FeeRefund.Sign())
			}
		}},
		{"SFC transactions", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				delegateTx(t, env.testEnv), callTx(t, env.testEnv, sfc.ContractAddress),
				callTx(t, env.testEnv, env.reader), delegateTx(t, env.testEnv),
			}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			for i, status := range []uint64{1, 0, 1, 1} {
				require.Equal(t, status, receipts[i].Status)
			}
		}},
		{"calls that read the total stake", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader)}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			// block processing reads it only before the first transaction, which
			// makes only that call cheaper
			require.Less(t, receipts[0].GasUsed, receipts[1].GasUsed)
		}},
		{"block context", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{callTx(t, env.testEnv, env.blockReader)}
		}, nil},
		{"value above the balance", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				env.Transfer(1, 2, new(big.Int).Lsh(common.Big1, 200)), callTx(t, env.testEnv, env.reader),
			}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			require.Equal(t, types.ReceiptStatusFailed, receipts[0].Status)
		}},
		{"contract creation", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{env.Contract(1, common.Big0, "0x6460006000fd6000526005601bf3")}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			require.NotZero(t, receipts[0].ContractAddress)
		}},
		{"failed contract creation", time.Second, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{env.Contract(1, common.Big0, "0x60006000fd"), callTx(t, env.testEnv, env.reader)}
		}, func(t *testing.T, block *evmcore.EvmBlock, receipts types.Receipts) {
			require.Equal(t, types.ReceiptStatusFailed, receipts[0].Status)
		}},
		{"epoch-sealing block", nextEpoch, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reader)}
		}, func(t *testing.T, block *evmcore.EvmBlock, _ types.Receipts) {
			require.True(t, internaltx.IsInternal(block.Transactions[0]))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := newReplayEnv(t)
			block, processed := env.processBlock(t, test.spent, test.txs(t, env)...)
			if test.check != nil {
				receipts, err := env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
				require.NoError(t, err)
				test.check(t, block, receipts)
			}
			requireSameTraces(t, env.testEnv, block, processed)
		})
	}
}

// The trace of a transaction that fails before it runs shows what was sent and
// why it failed.
func TestTraceOfValueAboveBalance(t *testing.T) {
	env := newReplayEnv(t)
	value, data := new(big.Int).Lsh(common.Big1, 200), []byte{1, 2, 3}
	opts := env.Pay(1)
	tx, err := opts.Signer(opts.From, types.NewTransaction(opts.Nonce.Uint64(), env.Address(2), value, 100000, opts.GasPrice, data))
	require.NoError(t, err)
	block, processed := env.processBlock(t, time.Second, tx)
	requireSameTraces(t, env.testEnv, block, processed)

	traces, err := ethapi.NewPublicTxTraceAPI(env.EthAPI).Transaction(context.Background(), tx.Hash())
	require.NoError(t, err)
	require.Len(t, *traces, 1)
	require.Equal(t, vm.ErrInsufficientBalance.Error(), (*traces)[0].Error)
	require.Equal(t, value, (*traces)[0].Action.Value.ToInt())
	require.Equal(t, data, []byte(*(*traces)[0].Action.Input))
}

// The EvmWriter precompile reverts every caller but the node driver, without
// running any opcode.
func TestTraceOfRevertedPrecompileTransaction(t *testing.T) {
	env := newReplayEnv(t)
	tx := callTx(t, env.testEnv, evmwriter.ContractAddress)
	block, processed := env.processBlock(t, time.Second, tx)
	requireSameTraces(t, env.testEnv, block, processed)

	traces, err := ethapi.NewPublicTxTraceAPI(env.EthAPI).Transaction(context.Background(), tx.Hash())
	require.NoError(t, err)
	require.Len(t, *traces, 1)
	require.Equal(t, "Reverted", (*traces)[0].Error)
	require.Nil(t, (*traces)[0].Result)
}

// A replay returns the real traces of a transaction to the SFC contract, with its
// inner calls.
func TestTraceReplayOfSfcTransaction(t *testing.T) {
	env := newReplayEnv(t)
	tx := delegateTx(t, env.testEnv)
	block, _ := env.processBlock(t, time.Second, tx)
	receipts, err := env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	env.store.txtraceStore = newTraceStore()
	traces, err := ethapi.NewPublicTxTraceAPI(env.EthAPI).Transaction(context.Background(), tx.Hash())
	require.NoError(t, err)
	require.Greater(t, len(*traces), 1)
	call := (*traces)[0]
	require.Empty(t, call.Error)
	require.Equal(t, sfc.ContractAddress, *call.Action.To)
	require.Equal(t, tx.Value(), call.Action.Value.ToInt())
	require.Equal(t, tx.Data(), []byte(*call.Action.Input))
	require.Equal(t, receipts[0].GasUsed, uint64(call.Result.GasUsed))
	direct := 0
	for _, trace := range *traces {
		if len(trace.TraceAddress) == 1 {
			direct++
		}
	}
	require.Equal(t, direct, int(call.Subtraces))
	inner := (*traces)[1]
	require.Equal(t, sfc.ContractAddress, *inner.Action.From)
	require.Equal(t, driverauth.ContractAddress, *inner.Action.To)
	require.Equal(t, []uint32{0}, inner.TraceAddress)
}

// An SFC transaction that fails after inner calls keeps them in its trace.
func TestTraceReplayOfFailedSfcTransaction(t *testing.T) {
	// what the delegation needs, to give it a little less
	measure := newReplayEnv(t)
	block, _ := measure.processBlock(t, time.Second, delegateTx(t, measure.testEnv))
	receipts, err := measure.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].Status)

	// the receipt also charges a tenth of the unused gas of the 1,000,000
	needed := (10*receipts[0].GasUsed - 1000000) / 9
	env := newReplayEnv(t)
	tx := delegateTxWithGas(t, env.testEnv, needed-2000)
	block, processed := env.processBlock(t, time.Second, tx)
	receipts, err = env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	require.Equal(t, types.ReceiptStatusFailed, receipts[0].Status)
	requireSameTraces(t, env.testEnv, block, processed)

	traces, err := ethapi.NewPublicTxTraceAPI(env.EthAPI).Transaction(context.Background(), tx.Hash())
	require.NoError(t, err)
	require.Greater(t, len(*traces), 1, "inner calls made before the failure")
	require.NotEmpty(t, (*traces)[0].Error)
	require.NotEqual(t, "sfc tx", (*traces)[0].Error)
}

// The base fee rises after a block that used much gas. Only the header from
// block processing has it.
func TestTraceReplayWithRaisedBaseFee(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) { rules.Blocks.MaxBlockGas = 8000000 })
	block, processed := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{dynamicFeeCallTx(t, env.testEnv, env.blockReader), callTx(t, env.testEnv, env.reader)})
	require.Len(t, block.Transactions, 2)
	require.Equal(t, 1, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "raised base fee")
	requireSameTraces(t, env.testEnv, block, processed)
}

// Block processing reads the stakes before a transaction that it then skips.
// If that includes the total stake, a later transaction doesn't read it.
func TestTraceReplayWithSkippedTransactions(t *testing.T) {
	env := newReplayEnv(t)
	old := env.Transfer(1, 2, common.Big1)
	env.processBlock(t, time.Second, old)
	first, second := callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader)
	block, processed := env.processEvents(t, time.Second, types.Transactions{old, first, old, second})
	require.Len(t, block.Transactions, 2)
	stored := env.store.GetBlock(idx.Block(block.NumberU64()))
	require.Equal(t, []uint32{0, 2}, stored.SkippedTxs)
	receipts, err := env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	require.Equal(t, receipts[0].GasUsed, receipts[1].GasUsed)
	requireSameTraces(t, env.testEnv, block, processed)
}

// One block can have everything: internal and skipped transactions, fee refunds,
// SFC transactions and failed ones.
func TestTraceReplayOfMixedBlock(t *testing.T) {
	env := newReplayEnv(t)
	old := env.Transfer(1, 2, common.Big1)
	env.processBlock(t, time.Second, old)
	block, processed := env.processEvents(t, nextEpoch, types.Transactions{
		old, callTx(t, env.testEnv, env.stakeReader), delegateTx(t, env.testEnv), callTx(t, env.testEnv, env.reverter),
		old, dynamicFeeCallTx(t, env.testEnv, env.blockReader), delegateTx(t, env.testEnv), callTx(t, env.testEnv, env.stakeReader),
	})
	stored := env.store.GetBlock(idx.Block(block.NumberU64()))
	require.Len(t, stored.SkippedTxs, 2)
	receipts, err := env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	internal := 0
	for internaltx.IsInternal(block.Transactions[internal]) {
		internal++
	}
	require.NotZero(t, internal)
	require.Len(t, block.Transactions, internal+6)
	for i, status := range []uint64{1, 1, 0, 1, 1, 1} {
		require.Equal(t, status, receipts[internal+i].Status, "transaction %d", i)
		require.Positive(t, receipts[internal+i].FeeRefund.Sign(), "transaction %d", i)
	}
	requireSameTraces(t, env.testEnv, block, processed)
}

// Internal transactions also deactivate validators that signed two different
// events.
func TestTraceReplayWithDeactivatedValidator(t *testing.T) {
	logger.SetTestMode(t)
	startEpoch := idx.Epoch(basiccheck.MaxLiableEpochs)
	env := newTestEnv(startEpoch, 3)
	defer env.Close()
	_, err := env.ApplyTxs(nextEpoch, env.Transfer(1, 1, common.Big0))
	require.NoError(t, err)

	var proof inter.EventsDoublesign
	for i := range proof.Pair {
		locator := inter.EventLocator{Epoch: startEpoch, Seq: 1, Lamport: idx.Lamport(i + 1), Creator: 1}
		sig, err := env.signer.Sign(env.pubkeys[0], locator.HashToSign().Bytes())
		require.NoError(t, err)
		proof.Pair[i].Locator = locator
		copy(proof.Pair[i].Sig[:], sig)
	}
	env.store.txtraceStore = newTraceStore()
	from := env.store.GetLatestBlockIndex() + 1
	require.NoError(t, env.ApplyMPs(nextEpoch, inter.MisbehaviourProof{EventsDoublesign: &proof}))
	require.False(t, env.store.GetValidators().Exists(1))

	processed, most := env.store.txtraceStore, 0
	for n := from; n <= env.store.GetLatestBlockIndex(); n++ {
		block := env.block(t, n)
		if count := len(block.Transactions); count != 0 {
			most = max(most, count)
			requireSameTraces(t, env, block, processed)
		}
	}
	require.Equal(t, 3, most, "one transaction more than an epoch-sealing block has")
}

// A block that activates an upgrade can change contracts between two
// transactions, which a replay can't repeat. Other upgrades start with the next
// block.
func TestTraceReplayOfUpgradeBlock(t *testing.T) {
	env := newReplayEnv(t)
	upgrade := func(change func(*opera.Upgrades)) (*evmcore.EvmBlock, *txtrace.Store) {
		bs, es := env.store.GetBlockState(), env.store.GetEpochState()
		rules := es.Rules.Copy()
		change(&rules.Upgrades)
		bs.DirtyRules = &rules
		env.store.SetBlockEpochState(bs, es)
		block, processed := env.processBlock(t, nextEpoch, env.Transfer(1, 2, common.Big1), delegateTx(t, env.testEnv))
		require.Equal(t, rules.Upgrades, env.store.GetRules().Upgrades)
		heights := env.store.GetUpgradeHeights()
		require.EqualValues(t, block.NumberU64()+1, heights[len(heights)-1].Height)
		return block, processed
	}
	block, processed := upgrade(func(u *opera.Upgrades) { u.ElemontPubkeyValidation = true })
	requireSameTraces(t, env.testEnv, block, processed)

	block, processed = upgrade(func(u *opera.Upgrades) { u.SfcV2Patch5 = true })
	require.True(t, internaltx.IsInternal(block.Transactions[0]))
	requireNoTraces(t, env.testEnv, env.EthAPI, block, "activated a contract upgrade")

	// saved traces don't need a replay
	env.store.txtraceStore = processed
	traces, err := ethapi.NewPublicTxTraceAPI(env.EthAPI).Block(context.Background(), numberOf(block))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(*traces), len(block.Transactions))

	block, processed = env.processBlock(t, time.Second, env.Transfer(1, 2, common.Big1))
	requireSameTraces(t, env.testEnv, block, processed)
}

// Without the rules of its epoch, a block can't be replayed.
func TestTraceReplayWithoutEpochState(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second, env.Transfer(1, 2, common.Big1))
	epoch := env.store.GetEpoch()
	env.processBlock(t, nextEpoch, env.Transfer(1, 2, common.Big1))
	require.Greater(t, env.store.GetEpoch(), epoch)
	require.NoError(t, env.store.table.BlockEpochStateHistory.Delete(epoch.Bytes()))
	env.store.cache.BlockEpochStateHistory.Remove(epoch)
	// the parent is in the same epoch; the whole message tells the two checks apart
	requireNoTraces(t, env.testEnv, env.EthAPI, block, fmt.Sprintf("the rules of epoch %d are not available", epoch))
}

// The first block after genesis has a parent with no epoch recorded for it.
func TestTraceReplayNextToGenesis(t *testing.T) {
	env := newTestEnv(2, 1)
	t.Cleanup(env.Close)
	genesis := *env.store.GetGenesisBlockIndex()
	env.store.txtraceStore = newTraceStore()
	receipts, err := env.ApplyTxs(time.Second, env.Transfer(1, 2, common.Big1))
	require.NoError(t, err)
	first := idx.Block(receipts[0].BlockNumber.Uint64())
	require.Equal(t, genesis+1, first)
	saved := env.store.txtraceStore
	requireSameTraces(t, env, env.block(t, first), saved)

	api := ethapi.NewPublicTxTraceAPI(env.EthAPI)
	ctx := context.Background()
	// the genesis block itself can't be replayed: its entries say so
	env.store.txtraceStore = newTraceStore()
	traces, err := api.Block(ctx, rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(genesis)))
	require.NoError(t, err)
	block := env.block(t, genesis)
	require.Len(t, *traces, len(block.Transactions))
	for i, trace := range *traces {
		require.Equal(t, ethapi.ErrGenesisBlock.Error(), trace.Error)
		stored, err := env.store.txtraceStore.GetTx(block.Transactions[i].Hash())
		require.NoError(t, err)
		require.Empty(t, stored, "nothing saved")
	}
	// and a range with it still works
	from, to := rpc.BlockNumberOrHashWithNumber(0), rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(first))
	for _, count := range []uint{0, 100} {
		all, err := api.Filter(ctx, ethapi.FilterArgs{FromBlock: &from, ToBlock: &to, Count: count})
		require.NoError(t, err, "count %d", count)
		require.NotEmpty(t, *all, "count %d", count)
	}
}

// A newer release can process blocks before the Elemont upgrade is active. A
// replay tries that only for blocks close to the upgrade.
func TestTraceReplayBeforeElemont(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) {
		rules.Upgrades.Elemont = false
		rules.Blocks.MaxBlockGas = 8000000
	})
	before := env.store.GetRules().Upgrades
	after := before
	after.Elemont = true
	check := func(block *evmcore.EvmBlock, processed *txtrace.Store, wantReplays int) {
		n, recorded := idx.Block(block.NumberU64()), env.store.GetUpgradeHeights()
		defer setUpgrades(env.testEnv, recorded...)
		setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: before}, opera.UpgradeHeight{Upgrades: after, Height: n + upgradeDistance - 1})
		// the old combination, the new one, and, only when the computed fee
		// actually differs from the flat one, v2.0.2-elemont's too
		requireSameTracesAfter(t, wantReplays, env.testEnv, block, processed)

		// other blocks return the error at once
		for _, heights := range [][]opera.UpgradeHeight{
			{{Upgrades: before}, {Upgrades: after, Height: n + upgradeDistance}},
			{{Upgrades: before}, {Upgrades: before, Height: n + 1}},
			{{Upgrades: after}},
		} {
			setUpgrades(env.testEnv, heights...)
			env.store.txtraceStore = newTraceStore()
			backend, replays := countReplays(env.testEnv)
			_, err := ethapi.NewPublicTxTraceAPI(backend).Block(context.Background(), numberOf(block))
			require.ErrorContains(t, err, "state mismatch")
			require.Equal(t, 1, *replays)
		}
	}
	// the computed fee equals the flat one here: only two candidates, not three
	block, processed := env.processBlock(t, time.Second, callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader))
	require.Zero(t, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "flat base fee")
	check(block, processed, 2)
	block, processed = env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{dynamicFeeCallTx(t, env.testEnv, env.blockReader)})
	require.Equal(t, 1, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "raised base fee")
	check(block, processed, 3)
}

// Without Podgorica there are no stake reads, so a replay before Elemont has no
// third way to run the block.
func TestReplayConditionsWithoutPodgorica(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) { rules.Blocks.MaxBlockGas = 8000000 })
	block, _ := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{dynamicFeeCallTx(t, env.testEnv, env.blockReader)})
	require.Equal(t, 1, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "raised base fee")

	rules := env.store.GetRules()
	rules.Upgrades.Elemont = false
	after := rules.Upgrades
	after.Elemont = true
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: rules.Upgrades},
		opera.UpgradeHeight{Upgrades: after, Height: idx.Block(block.NumberU64()) + upgradeDistance - 1})

	for podgorica, want := range map[bool]int{true: 3, false: 2} {
		rules.Upgrades.Podgorica = podgorica
		conditions, err := env.EthAPI.replayConditions(block, rules)
		require.NoError(t, err)
		require.Len(t, conditions, want, "podgorica %v", podgorica)
	}
}

// A contract can pass BASEFEE to another call that doesn't log or return it,
// so a wrong base fee isn't caught by the receipt, the logs or the state root
// either. Close to an upgrade, where more than one base fee is tried, this
// must still be caught, by comparing the matching candidates' traces instead.
func TestTraceReplayAmbiguousBaseFee(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) { rules.Blocks.MaxBlockGas = 8000000 })
	block, _ := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{callTx(t, env.testEnv, env.caller)})
	require.Equal(t, 1, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "raised base fee")

	n, before := idx.Block(block.NumberU64()), env.store.GetRules().Upgrades
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: before}, opera.UpgradeHeight{Upgrades: before, Height: n + upgradeDistance - 1})

	env.store.txtraceStore = newTraceStore()
	backend, replays := countReplays(env.testEnv)
	_, err := ethapi.NewPublicTxTraceAPI(backend).Block(context.Background(), numberOf(block))
	require.ErrorContains(t, err, "matches more than one way to run it")
	require.Equal(t, 2, *replays)

	// not only trace_block: every way to ask for this block's traces must
	// refuse the same way, and save nothing.
	requireNoTraces(t, env.testEnv, env.EthAPI, block, "matches more than one way to run it")
}

// A legacy transaction's gas use doesn't depend on the base fee, and a log
// isn't part of the state root, so a wrong base fee a contract only logs
// isn't caught by any of those. Far from a recorded upgrade, the replay
// tries only the flat base fee, which is wrong once the parent is busy
// enough to raise it; this must still be caught, by the log instead.
func TestTraceReplayLegacyLogsWrongBaseFee(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) {
		rules.Upgrades.Elemont = false
		rules.Blocks.MaxBlockGas = 8000000
	})
	block, _ := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{callTx(t, env.testEnv, env.baseFeeLog)})
	require.Equal(t, 1, block.BaseFee.Cmp(env.store.GetRules().Economy.MinGasPrice), "raised base fee")
	require.False(t, env.EthAPI.closeToUpgrade(idx.Block(block.NumberU64()), func(_, _ opera.Upgrades) bool { return true }), "no retry available")

	env.store.txtraceStore = newTraceStore()
	backend, replays := countReplays(env.testEnv)
	_, err := ethapi.NewPublicTxTraceAPI(backend).Block(context.Background(), numberOf(block))
	require.ErrorContains(t, err, "state mismatch")
	require.Equal(t, 1, *replays)
}

// oldStakeReads makes the stake reads of release v2.0.0-rc.1, see
// GetAvailablePaybackByAddress in its payback/payback_cache.go.
func oldStakeReads(evm *vm.EVM, payback, sender common.Address) {
	read := func(contract common.Address, data []byte) (*big.Int, error) {
		result, _, err := evm.StaticCall(vm.AccountRef(sender), contract, data, 21000)
		return new(big.Int).SetBytes(result), err
	}
	selector := func(signature string) []byte { return crypto.Keccak256([]byte(signature))[:4] }
	stake, _ := read(payback, append(selector("getStake(address)"), common.LeftPadBytes(sender.Bytes(), 32)...))
	minStake, _ := read(payback, selector("minStake()"))
	if stake.Cmp(minStake) < 0 {
		return
	}
	if _, err := read(sfc.ContractAddress, selector("baseRewardPerSecond()")); err != nil {
		return
	}
	if _, err := read(sfc.ContractAddress, selector("totalStake()")); err != nil {
		return
	}
	_, _ = read(payback, selector("totalStake()"))
}

func TestCloseToUpgrade(t *testing.T) {
	env := newReplayEnv(t)
	before := env.store.GetRules().Upgrades
	before.Elemont = false
	after := before
	after.Elemont = true
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: before, Height: 1}, opera.UpgradeHeight{Upgrades: after, Height: 20000}, opera.UpgradeHeight{Upgrades: after, Height: 40000})
	elemont := func(before, after opera.Upgrades) bool { return !before.Elemont && after.Elemont }
	for n, want := range map[idx.Block]bool{
		1: false, 20000 - upgradeDistance: false, 20001 - upgradeDistance: true, 20000: true,
		19999 + upgradeDistance: true, 20000 + upgradeDistance: false, 40000: false,
	} {
		require.Equal(t, want, env.EthAPI.closeToUpgrade(n, elemont), "block %d", n)
	}
	require.True(t, env.EthAPI.closeToUpgrade(40000, func(_, _ opera.Upgrades) bool { return true }))
	setUpgrades(env.testEnv)
	require.False(t, env.EthAPI.closeToUpgrade(1, elemont))
}

// Release v2.0.0-rc.1 read the total stake before every transaction. It and the
// first releases with Elemont always used the minimum gas price as the base fee.
func TestTraceReplayOfOldReleases(t *testing.T) {
	for _, test := range []struct {
		name    string
		elemont bool
		replays int // of a block close to an upgrade
	}{{"v2.0.0-rc.1", false, 1}, {"before v2.0.3-elemont", true, 2}} {
		t.Run(test.name, func(t *testing.T) { testTraceReplayOfOldRelease(t, test.elemont, test.replays) })
	}
}

func testTraceReplayOfOldRelease(t *testing.T, elemont bool, wantReplays int) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) {
		rules.Upgrades.Elemont = elemont
		rules.Blocks.MaxBlockGas = 8000000
	})
	block, _ := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader), dynamicFeeCallTx(t, env.testEnv, env.blockReader)})
	require.Len(t, block.Transactions, 3)
	number, rules := idx.Block(block.NumberU64()), env.store.GetRules()
	readStakes := env.paybackCache.BlockStakeReads(rules)
	if !elemont {
		readStakes = func(sender common.Address, evm *vm.EVM) { oldStakeReads(evm, rules.Economy.QuotaCacheAddress, sender) }
	}

	// process the block again as the old release did
	statedb, err := env.store.evm.StateDB(env.store.GetBlock(number - 1).Root)
	require.NoError(t, err)
	header := block.Header()
	header.GasLimit, header.BaseFee = math.MaxUint64, rules.Economy.MinGasPrice
	config := env.store.GetEvmChainConfig()
	signer := gsignercache.Wrap(types.MakeSigner(config, header.Number))
	receipts, gasUsed := make(types.Receipts, len(block.Transactions)), uint64(0)
	for i, tx := range block.Transactions {
		msg, err := evmcore.TxAsMessage(tx, signer, header.BaseFee)
		require.NoError(t, err)
		statedb.Prepare(tx.Hash(), i)
		evm := vm.NewEVM(evmcore.NewEVMBlockContext(header, env.EthAPI.state, nil), evmcore.NewEVMTxContext(msg), statedb, config, opera.DefaultVMConfig)
		readStakes(msg.From(), evm)
		result, err := evmcore.ApplyMessage(evm, msg, new(evmcore.GasPool).AddGas(math.MaxUint64), big.NewInt(1000))
		require.NoError(t, err)
		require.NoError(t, result.Err)
		statedb.Finalise(true)
		gasUsed += result.UsedGas
		receipts[i] = &types.Receipt{
			Type: tx.Type(), Status: types.ReceiptStatusSuccessful, CumulativeGasUsed: gasUsed, GasUsed: result.UsedGas,
			FeeRefund: result.FeeRefund, TxHash: tx.Hash(), BlockHash: block.Hash, BlockNumber: block.Number, TransactionIndex: uint(i),
		}
	}
	require.Equal(t, !elemont, receipts[0].GasUsed == receipts[1].GasUsed)
	upgrade := opera.UpgradeHeight{Upgrades: rules.Upgrades, Height: number}
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: rules.Upgrades}, upgrade)
	requireNoTraces(t, env.testEnv, &replayBackend{
		EthAPIBackend:  env.EthAPI,
		changeReceipts: func(stored types.Receipts) { copy(stored, receipts) },
	}, block, "state mismatch") // the state root is still that of the new release

	stored := env.store.GetBlock(number)
	stored.Root, stored.GasUsed = hash.Hash(statedb.IntermediateRoot(true)), gasUsed
	env.store.SetBlock(number, stored)
	env.store.evm.SetReceipts(number, receipts)
	env.forgetBlock(block)

	env.store.txtraceStore = newTraceStore()
	backend, replays := countReplays(env.testEnv)
	api := ethapi.NewPublicTxTraceAPI(backend)
	traces, err := api.Block(context.Background(), numberOf(block))
	require.NoError(t, err)
	require.Equal(t, wantReplays, *replays)
	last := (*traces)[len(*traces)-1]
	price := new(big.Int).Mul(rules.Economy.MinGasPrice, common.Big2) // the base fee and the tip
	require.Equal(t, common.BigToHash(new(big.Int).SetUint64(math.MaxUint64)).Hex()+
		common.BigToHash(rules.Economy.MinGasPrice).Hex()[2:]+common.BigToHash(price).Hex()[2:], last.Result.Output.String())
	for _, trace := range *traces {
		if len(trace.TraceAddress) == 0 {
			require.EqualValues(t, receipts[trace.TransactionPosition].GasUsed, trace.Result.GasUsed)
		}
	}

	// far from an upgrade, there is only one replay
	if upgrade.Height = number + upgradeDistance; wantReplays == 2 {
		setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: rules.Upgrades}, upgrade)
		env.store.txtraceStore, *replays = newTraceStore(), 0
		_, err = api.Block(context.Background(), numberOf(block))
		require.ErrorContains(t, err, "state mismatch")
		require.Equal(t, 1, *replays)
	}
}

// v2.0.2-elemont also ran before the chain's rules recorded the Elemont
// upgrade: the new stake reads, but still the flat base fee. Close to the
// recorded upgrade, the replay must try that combination too, not only the
// one release before it used.
func TestTraceReplayOfElemontTransition(t *testing.T) {
	env := newReplayEnv(t)
	env.changeRules(func(rules *opera.Rules) {
		rules.Upgrades.Elemont = false
		rules.Blocks.MaxBlockGas = 8000000
	})
	block, _ := env.processEvents(t, time.Second,
		types.Transactions{callTxWithGas(t, env.testEnv, env.looper, maxGasLimit)},
		types.Transactions{callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader), dynamicFeeCallTx(t, env.testEnv, env.blockReader)})
	require.Len(t, block.Transactions, 3)
	number, rules := idx.Block(block.NumberU64()), env.store.GetRules()
	readStakes := env.paybackCache.BlockStakeReads(rules) // v2.0.2-elemont's reads, the current ones

	// process the block again as v2.0.2-elemont did: the current reads, flat fee
	statedb, err := env.store.evm.StateDB(env.store.GetBlock(number - 1).Root)
	require.NoError(t, err)
	header := block.Header()
	header.GasLimit, header.BaseFee = math.MaxUint64, rules.Economy.MinGasPrice
	config := env.store.GetEvmChainConfig()
	signer := gsignercache.Wrap(types.MakeSigner(config, header.Number))
	receipts, gasUsed := make(types.Receipts, len(block.Transactions)), uint64(0)
	for i, tx := range block.Transactions {
		msg, err := evmcore.TxAsMessage(tx, signer, header.BaseFee)
		require.NoError(t, err)
		statedb.Prepare(tx.Hash(), i)
		evm := vm.NewEVM(evmcore.NewEVMBlockContext(header, env.EthAPI.state, nil), evmcore.NewEVMTxContext(msg), statedb, config, opera.DefaultVMConfig)
		readStakes(msg.From(), evm)
		result, err := evmcore.ApplyMessage(evm, msg, new(evmcore.GasPool).AddGas(math.MaxUint64), big.NewInt(1000))
		require.NoError(t, err)
		require.NoError(t, result.Err)
		statedb.Finalise(true)
		gasUsed += result.UsedGas
		receipts[i] = &types.Receipt{
			Type: tx.Type(), Status: types.ReceiptStatusSuccessful, CumulativeGasUsed: gasUsed, GasUsed: result.UsedGas,
			FeeRefund: result.FeeRefund, TxHash: tx.Hash(), BlockHash: block.Hash, BlockNumber: block.Number, TransactionIndex: uint(i),
		}
	}
	require.NotEqual(t, receipts[0].GasUsed, receipts[1].GasUsed) // the current reads make only the first call read the stake

	after := rules.Upgrades
	after.Elemont = true // the chain's rules record this upgrade next
	upgrade := opera.UpgradeHeight{Upgrades: after, Height: number}
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: rules.Upgrades}, upgrade)
	requireNoTraces(t, env.testEnv, &replayBackend{
		EthAPIBackend:  env.EthAPI,
		changeReceipts: func(stored types.Receipts) { copy(stored, receipts) },
	}, block, "state mismatch") // the state root is still that of the real release

	stored := env.store.GetBlock(number)
	stored.Root, stored.GasUsed = hash.Hash(statedb.IntermediateRoot(true)), gasUsed
	env.store.SetBlock(number, stored)
	env.store.evm.SetReceipts(number, receipts)
	env.forgetBlock(block)

	env.store.txtraceStore = newTraceStore()
	backend, replays := countReplays(env.testEnv)
	api := ethapi.NewPublicTxTraceAPI(backend)
	_, err = api.Block(context.Background(), numberOf(block))
	require.NoError(t, err)
	require.Equal(t, 3, *replays) // the old combination, the new one, and v2.0.2-elemont's

	// far from the recorded upgrade, there is only one replay, and it mismatches
	upgrade.Height = number + upgradeDistance
	setUpgrades(env.testEnv, opera.UpgradeHeight{Upgrades: rules.Upgrades}, upgrade)
	env.store.txtraceStore, *replays = newTraceStore(), 0
	_, err = api.Block(context.Background(), numberOf(block))
	require.ErrorContains(t, err, "state mismatch")
	require.Equal(t, 1, *replays)
}

// A replay whose results differ from the block returns an error, and no trace of
// the block is saved.
func TestTraceReplayChecksBlock(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second,
		env.Transfer(1, 2, common.Big1), delegateTx(t, env.testEnv),
		callTx(t, env.testEnv, sfc.ContractAddress), callTx(t, env.testEnv, env.reverter), // both revert
		env.Transfer(1, 2, common.Big1), delegateTx(t, env.testEnv))
	receipts, err := env.EthAPI.GetReceiptsByNumber(context.Background(), rpc.BlockNumber(block.NumberU64()))
	require.NoError(t, err)
	for i, status := range []uint64{1, 1, 0, 0, 1, 1} {
		require.Equal(t, status, receipts[i].Status, "transaction %d", i)
	}

	for name, change := range map[string]func(*types.Receipt){
		"status":     func(r *types.Receipt) { r.Status = 1 - r.Status },
		"gas":        func(r *types.Receipt) { r.GasUsed++ },
		"refund":     func(r *types.Receipt) { r.FeeRefund = new(big.Int).Lsh(common.Big1, 100) },
		"state root": func(r *types.Receipt) { r.FeeRefund = new(big.Int).Sub(r.FeeRefund, common.Big1) },
	} {
		t.Run(name, func(t *testing.T) {
			for i := range block.Transactions {
				requireNoTraces(t, env.testEnv, &replayBackend{
					EthAPIBackend:  env.EthAPI,
					changeReceipts: func(receipts types.Receipts) { change(receipts[i]) },
				}, block, "state mismatch")
			}
		})
	}
	t.Run("block", func(t *testing.T) {
		requireNoTraces(t, env.testEnv, &replayBackend{
			EthAPIBackend: env.EthAPI,
			changeBlock:   func(block *evmcore.EvmBlock) { block.Root[0]++ },
		}, block, "state mismatch")
	})
	t.Run("message", func(t *testing.T) {
		api := ethapi.NewPublicTxTraceAPI(&replayBackend{
			EthAPIBackend:  env.EthAPI,
			changeReceipts: func(receipts types.Receipts) { receipts[4].GasUsed = 1 },
		})
		_, err := api.Block(context.Background(), numberOf(block))
		require.EqualError(t, err, "cannot replay tx "+block.Transactions[4].Hash().Hex()+": state mismatch: 21000 gas used, the receipt has 1")
	})
	// without a change, the same block has traces
	env.store.txtraceStore = newTraceStore()
	_, err = ethapi.NewPublicTxTraceAPI(env.EthAPI).Block(context.Background(), numberOf(block))
	require.NoError(t, err)
}

// A cancelled request stops the replay, and saves nothing.
func TestTraceReplayStopsWhenCancelled(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second, delegateTx(t, env.testEnv), env.Transfer(1, 2, common.Big1))
	ctx, cancel := context.WithCancel(context.Background())
	db := memorydb.New()
	env.store.txtraceStore = txtrace.NewStore(db)
	api := ethapi.NewPublicTxTraceAPI(&replayBackend{EthAPIBackend: env.EthAPI, onState: cancel})
	_, err := api.Block(ctx, numberOf(block))
	require.ErrorIs(t, err, context.Canceled)
	it := db.NewIterator(nil, nil)
	defer it.Release()
	require.False(t, it.Next())
}

// Replays of the same block at the same time give the same traces.
func TestTraceReplaysAtTheSameTime(t *testing.T) {
	env := newReplayEnv(t)
	block, processed := env.processBlock(t, time.Second, callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.reader))
	env.forgetBlock(block)
	env.store.txtraceStore = newTraceStore()
	api := ethapi.NewPublicTxTraceAPI(env.EthAPI)
	var wg sync.WaitGroup
	results, errs := make([]*[]optrace.ActionTrace, 8), make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = api.Block(context.Background(), numberOf(block))
		}()
	}
	wg.Wait()
	var want []optrace.ActionTrace
	for _, tx := range block.Transactions {
		data, err := processed.GetTx(tx.Hash())
		require.NoError(t, err)
		var traces []optrace.ActionTrace
		require.NoError(t, json.Unmarshal(data, &traces))
		want = append(want, traces...)
	}
	wantJSON, err := json.Marshal(want)
	require.NoError(t, err)
	for i := range results {
		require.NoError(t, errs[i])
		got, err := json.Marshal(results[i])
		require.NoError(t, err)
		require.JSONEq(t, string(wantJSON), string(got))
	}
}

type failingTraceDB struct{ kvdb.Store }

var errTraceDB = errors.New("read failed")

func (failingTraceDB) Get([]byte) ([]byte, error) { return nil, errTraceDB }

// A saved trace that can't be read isn't replaced.
func TestTraceReplayKeepsUnreadableTraces(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second, env.Transfer(1, 2, common.Big1))
	ctx, tx := context.Background(), block.Transactions[0].Hash()
	api := ethapi.NewPublicTxTraceAPI(env.EthAPI)

	db := memorydb.New()
	require.NoError(t, db.Put(tx.Bytes(), []byte("damaged")))
	for _, store := range []kvdb.Store{db, failingTraceDB{db}} {
		env.store.txtraceStore = txtrace.NewStore(store)
		_, err := api.Block(ctx, numberOf(block))
		require.Error(t, err)
		require.Equal(t, 1, strings.Count(err.Error(), tx.Hex()))
		_, err = api.Transaction(ctx, tx)
		require.Error(t, err)
		saved, err := db.Get(tx.Bytes())
		require.NoError(t, err)
		require.Equal(t, "damaged", string(saved))
	}
	_, err := api.Block(ctx, numberOf(block))
	require.ErrorIs(t, err, errTraceDB)

	// without a database for traces, they are replayed and not saved
	env.store.txtraceStore = nil
	traces, err := api.Block(ctx, numberOf(block))
	require.NoError(t, err)
	require.Len(t, *traces, 1)
}

// A replay only traces the transactions without a saved trace.
func TestTraceReplayKeepsSavedTraces(t *testing.T) {
	require := require.New(t)
	ctx := context.Background()
	env := newReplayEnv(t)
	block, processed := env.processBlock(t, time.Second,
		env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reader), env.Transfer(1, 2, common.Big1))
	number := rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(block.Number.Int64()))
	api := ethapi.NewPublicTxTraceAPI(env.EthAPI)

	for missing := range block.Transactions {
		env.store.txtraceStore = newTraceStore()
		marked := make([][]byte, len(block.Transactions))
		for i, tx := range block.Transactions {
			if i == missing {
				continue
			}
			var traces []optrace.ActionTrace
			data, err := processed.GetTx(tx.Hash())
			require.NoError(err)
			require.NoError(json.Unmarshal(data, &traces))
			traces[0].Error = "saved before"
			marked[i], err = json.Marshal(traces)
			require.NoError(err)
			require.NoError(env.store.txtraceStore.SetTxTrace(tx.Hash(), marked[i]))
		}

		got, err := api.Block(ctx, number)
		require.NoError(err)
		require.Len(*got, len(block.Transactions))
		for i, tx := range block.Transactions {
			require.Equal(tx.Hash(), (*got)[i].TransactionHash, "the order of the block")
			data, err := env.store.txtraceStore.GetTx(tx.Hash())
			require.NoError(err)
			if i == missing {
				require.Empty((*got)[i].Error)
				require.NotEmpty(data)
			} else {
				require.Equal("saved before", (*got)[i].Error)
				require.Equal(marked[i], data)
			}
		}
	}
}

// A request whose own time limit already passed doesn't still write what it
// computed: TxTraceSave checks that itself, not only its callers.
func TestTxTraceSaveChecksTimeLimit(t *testing.T) {
	env := newReplayEnv(t)
	env.store.txtraceStore = newTraceStore()
	h := common.Hash{1}

	data := []byte("[]") // a validly encoded, if empty, list of traces

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := env.EthAPI.TxTraceSave(ctx, h, data)
	require.ErrorIs(t, err, context.Canceled)

	stored, err := env.EthAPI.TxTraceByHash(context.Background(), h)
	require.NoError(t, err)
	require.Nil(t, stored, "a cancelled save must not have written anything")

	// an ordinary request still saves normally
	require.NoError(t, env.EthAPI.TxTraceSave(context.Background(), h, data))
	stored, err = env.EthAPI.TxTraceByHash(context.Background(), h)
	require.NoError(t, err)
	require.NotNil(t, stored)
}

// The EvmWriter contract of block processing changes with the rules, so a replay
// has its own, with the rules of its block.
func TestTraceReplayHasOwnEvmWriter(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second, env.Transfer(1, 2, common.Big1))
	replay, err := env.EthAPI.BlockReplay(block)
	require.NoError(t, err)
	processing := opera.DefaultVMConfig.StatePrecompiles[evmwriter.ContractAddress].(*evmwriter.PreCompiledContract)
	payback := env.store.GetRules().Economy.QuotaCacheAddress
	processing.SetPaybackProxyAddr(common.Address{1})
	defer processing.SetPaybackProxyAddr(payback)

	contractABI, err := abi.JSON(strings.NewReader(evmwriter.ContractABI))
	require.NoError(t, err)
	input, err := contractABI.Pack("setStorage", payback, [32]byte{1}, [32]byte{1})
	require.NoError(t, err)
	statedb, err := env.store.evm.StateDB(hash.Hash(block.Root))
	require.NoError(t, err)
	run := func(contract vm.PrecompiledStateContract) error {
		_, _, err := contract.Run(statedb, vm.BlockContext{}, vm.TxContext{}, driver.ContractAddress, input, 100000)
		return err
	}
	require.NoError(t, run(processing))
	require.ErrorIs(t, run(replay.VMConfig.StatePrecompiles[evmwriter.ContractAddress]), vm.ErrExecutionReverted, "the payback contract is protected")
}

// cancelOnSave cancels the request once the first trace is saved.
type cancelOnSave struct {
	*EthAPIBackend
	cancel context.CancelFunc
}

func (b cancelOnSave) TxTraceSave(ctx context.Context, h common.Hash, data []byte) error {
	defer b.cancel()
	return b.EthAPIBackend.TxTraceSave(ctx, h, data)
}

// The time can run out while the traces of a replayed block are saved. The
// answer must still have all of them.
func TestTraceReplayTimeLimitWhileSaving(t *testing.T) {
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second,
		env.Transfer(1, 2, common.Big1), env.Transfer(1, 2, common.Big1), env.Transfer(1, 2, common.Big1))
	env.store.txtraceStore = newTraceStore()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	traces, err := ethapi.NewPublicTxTraceAPI(cancelOnSave{env.EthAPI, cancel}).Block(ctx, numberOf(block))

	require.NoError(t, err)
	require.Len(t, *traces, len(block.Transactions))
}
