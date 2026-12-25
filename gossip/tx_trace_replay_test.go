package gossip

import (
	"context"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/gossip/contract/sfc100"
	"github.com/Fantom-foundation/go-opera/gossip/txtrace"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/logger"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
	optrace "github.com/Fantom-foundation/go-opera/txtrace"
	"github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/utils/signers/internaltx"
)

func newTraceStore() *txtrace.Store { return txtrace.NewStore(memorydb.New()) }

// callTx calls a contract from the first validator's account, without data.
func callTx(t *testing.T, env *testEnv, contract common.Address) *types.Transaction {
	opts := env.Pay(1)
	tx, err := opts.Signer(opts.From, types.NewTransaction(opts.Nonce.Uint64(), contract, common.Big0, 100000, opts.GasPrice, nil))
	require.NoError(t, err)
	return tx
}

// delegateTx sends one coin to the SFC contract.
func delegateTx(t *testing.T, env *testEnv) *types.Transaction {
	contract, err := sfc100.NewContract(sfc.ContractAddress, env)
	require.NoError(t, err)
	opts := env.Pay(1, utils.ToVC(1))
	opts.GasLimit = 1000000
	tx, err := contract.Delegate(opts, common.Big1)
	require.NoError(t, err)
	return tx
}

func tracesOf(traces []optrace.ActionTrace, tx *types.Transaction) (res []optrace.ActionTrace) {
	for _, trace := range traces {
		if trace.TransactionHash == tx.Hash() {
			res = append(res, trace)
		}
	}
	return res
}

func outputOf(trace optrace.ActionTrace) string {
	if trace.Result == nil || trace.Result.Output == nil {
		return ""
	}
	return trace.Result.Output.String()
}

// replayBackend gives access to the state of the last replay. If changed is
// not negative, it returns the opposite status for that receipt.
type replayBackend struct {
	*EthAPIBackend
	changed int
	state   *state.StateDB
}

func (b *replayBackend) StateAndHeaderByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*state.StateDB, *evmcore.EvmHeader, error) {
	statedb, header, err := b.EthAPIBackend.StateAndHeaderByNumberOrHash(ctx, number)
	b.state = statedb
	return statedb, header, err
}

func (b *replayBackend) GetReceiptsByNumber(ctx context.Context, number rpc.BlockNumber) (types.Receipts, error) {
	receipts, err := b.EthAPIBackend.GetReceiptsByNumber(ctx, number)
	if err != nil || b.changed < 0 {
		return receipts, err
	}
	receipts = append(types.Receipts{}, receipts...)
	receipt := *receipts[b.changed]
	receipt.Status = 1 - receipt.Status
	receipts[b.changed] = &receipt
	return receipts, nil
}

// replayEnv is a network whose fees are refunded, with a contract that returns
// the balance of its caller, one that always reverts and one that reads the
// total stake of the SFC contract.
type replayEnv struct {
	*testEnv
	reader, reverter, stakeReader common.Address
}

func newReplayEnv(t *testing.T) *replayEnv {
	logger.SetTestMode(t)
	env := &replayEnv{testEnv: newTestEnv(2, 1)}
	t.Cleanup(env.Close)

	var contracts [4]common.Address
	for i, code := range []string{
		"0x6c600160541b60005260206000f3600052600d6013f3", // returns 2**84
		"0x69333160005260206000f3600052600a6016f3",       // returns the caller's balance
		"0x6460006000fd6000526005601bf3",                 // reverts
		// calls totalStake() of the SFC contract
		"0x602880600b6000396000f3" + "638b0e9f3f600052600060006004601c73" + sfc.ContractAddress.Hex()[2:] + "5afa00",
	} {
		receipts, err := env.ApplyTxs(time.Second, env.Contract(1, common.Big0, code))
		require.NoError(t, err)
		require.Equal(t, types.ReceiptStatusSuccessful, receipts[0].Status)
		contracts[i] = receipts[0].ContractAddress
	}
	env.reader, env.reverter, env.stakeReader = contracts[1], contracts[2], contracts[3]

	// read the payback stakes from the first contract, so that fees are refunded
	bs, es := env.store.GetBlockState(), env.store.GetEpochState()
	es.Rules.Economy.QuotaCacheAddress = contracts[0]
	env.store.SetBlockEpochState(bs, es)
	prev := es.Copy()
	prev.EpochStart = prev.PrevEpochStart + inter.Timestamp(1000*time.Second)
	env.store.SetHistoryBlockEpochState(es.Epoch-1, bs, prev)
	return env
}

// processBlock applies the transactions in one block, and returns the traces
// that the node saved while it processed the block.
func (env *replayEnv) processBlock(t *testing.T, spent time.Duration, txs ...*types.Transaction) (*evmcore.EvmBlock, *txtrace.Store) {
	env.store.txtraceStore = newTraceStore()
	// the next event only takes transactions of a sender whose earlier ones are
	// confirmed, and its time decides whether its block seals the epoch
	events := 0
	require.NoError(t, env.EmitUntil(func() bool { events++; return events > 4 }))
	receipts, err := env.ApplyTxs(spent, txs...)
	require.NoError(t, err)
	require.Len(t, receipts, len(txs))
	block, err := env.EthAPI.BlockByNumber(context.Background(), rpc.BlockNumber(receipts[0].BlockNumber.Int64()))
	require.NoError(t, err)

	external := 0
	for _, tx := range block.Transactions {
		if !internaltx.IsInternal(tx) {
			external++
		}
	}
	require.Equal(t, len(txs), external, "all transactions must be in one block")
	return block, env.store.txtraceStore
}

func isSfcTx(tx *types.Transaction) bool { return tx.To() != nil && *tx.To() == sfc.ContractAddress }

// Replays must give the same traces and the same state as block processing.
// Only SFC transactions have a shorter trace.
func TestTraceReplaysMatchBlockProcessing(t *testing.T) {
	const totalStakeCase = "calls that read the total stake"
	for _, test := range []struct {
		name     string
		spent    time.Duration
		internal bool
		txs      func(t *testing.T, env *replayEnv) []*types.Transaction
	}{
		{"normal block", time.Second, false, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reverter), callTx(t, env.testEnv, env.reader),
			}
		}},
		{"SFC transactions", time.Second, false, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				delegateTx(t, env.testEnv), delegateTx(t, env.testEnv), env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reader),
			}
		}},
		{totalStakeCase, time.Second, false, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				callTx(t, env.testEnv, env.stakeReader), callTx(t, env.testEnv, env.stakeReader),
			}
		}},
		{"epoch-sealing block", nextEpoch, true, func(t *testing.T, env *replayEnv) []*types.Transaction {
			return []*types.Transaction{
				env.Transfer(1, 2, common.Big1), callTx(t, env.testEnv, env.reader),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			require := require.New(t)
			ctx := context.Background()
			env := newReplayEnv(t)
			block, processed := env.processBlock(t, test.spent, test.txs(t, env)...)
			number := rpc.BlockNumber(block.Number.Int64())
			receipts, err := env.EthAPI.GetReceiptsByNumber(ctx, number)
			require.NoError(err)
			require.Equal(test.internal, internaltx.IsInternal(block.Transactions[0]))
			if test.name == totalStakeCase {
				// block processing reads it only before the first transaction,
				// which makes only that call cheaper
				require.Less(receipts[0].GasUsed, receipts[1].GasUsed)
			}

			parent, _, err := env.EthAPI.StateAndHeaderByNumberOrHash(ctx, rpc.BlockNumberOrHashWithNumber(number-1))
			require.NoError(err)
			sender := env.Address(1)
			balance, nonce := parent.GetBalance(sender), parent.GetNonce(sender)

			// all transactions of the block
			backend := &replayBackend{EthAPIBackend: env.EthAPI, changed: -1}
			api := ethapi.NewPublicTxTraceAPI(backend)
			env.store.txtraceStore = newTraceStore()
			replayed, err := api.Block(ctx, rpc.BlockNumberOrHashWithNumber(number))
			require.NoError(err)
			if !isSfcTx(block.Transactions[len(block.Transactions)-1]) {
				require.Equal(block.Root, backend.state.IntermediateRoot(true), "state after the block")
			}

			for i, tx := range block.Transactions {
				var want []optrace.ActionTrace
				data, err := processed.GetTx(tx.Hash())
				require.NoError(err)
				require.NoError(json.Unmarshal(data, &want))

				// the block up to this transaction
				env.store.txtraceStore = newTraceStore()
				single, err := api.Transaction(ctx, tx.Hash())
				require.NoError(err)

				for _, got := range [][]optrace.ActionTrace{tracesOf(*replayed, tx), *single} {
					if isSfcTx(tx) {
						require.Len(got, 1)
						require.Equal("sfc tx", got[0].Error)
						continue
					}
					require.Len(got, len(want))
					for j := range got {
						require.Equal(want[j].Error, got[j].Error)
						require.Equal(outputOf(want[j]), outputOf(got[j]))
					}
					// a reverted transaction has no result
					require.Equal(want[0].Result == nil, got[0].Result == nil)
					if want[0].Result != nil {
						require.Equal(want[0].Result.GasUsed, got[0].Result.GasUsed)
					}
				}

				if internaltx.IsInternal(tx) {
					continue
				}
				receipt := receipts[i]
				require.NotNil(receipt.FeeRefund)
				require.Positive(receipt.FeeRefund.Sign())
				fee := new(big.Int).Mul(tx.GasPrice(), new(big.Int).SetUint64(receipt.GasUsed))
				balance = new(big.Int).Sub(balance, fee.Sub(fee, receipt.FeeRefund))
				if receipt.Status == types.ReceiptStatusSuccessful {
					balance.Sub(balance, tx.Value())
				}
				nonce++
				if !isSfcTx(tx) { // the last transaction is not run if it is one
					require.Equal(balance.String(), backend.state.GetBalance(sender).String(), "balance after transaction %d", i)
					require.Equal(nonce, backend.state.GetNonce(sender), "nonce after transaction %d", i)
				}
			}
		})
	}
}

// A replay stops after a failed transaction.
func TestTraceReplayStopsAfterFailedTransaction(t *testing.T) {
	require := require.New(t)
	ctx := context.Background()
	env := newReplayEnv(t)
	block, _ := env.processBlock(t, time.Second,
		env.Transfer(1, 2, common.Big1), delegateTx(t, env.testEnv),
		callTx(t, env.testEnv, sfc.ContractAddress), callTx(t, env.testEnv, env.reverter), // both revert
		env.Transfer(1, 2, common.Big1), env.Transfer(1, 2, common.Big1))
	number := rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(block.Number.Int64()))
	receipts, err := env.EthAPI.GetReceiptsByNumber(ctx, rpc.BlockNumber(block.Number.Int64()))
	require.NoError(err)
	for i, status := range []uint64{1, 1, 0, 0, 1, 1} {
		require.Equal(status, receipts[i].Status, "transaction %d", i)
	}

	for failed, failedTx := range block.Transactions {
		api := ethapi.NewPublicTxTraceAPI(&replayBackend{EthAPIBackend: env.EthAPI, changed: failed})
		check := func(name string, err error) {
			require.ErrorContains(err, "state mismatch", name)
			for i, tx := range block.Transactions {
				saved, err := env.store.txtraceStore.GetTx(tx.Hash())
				require.NoError(err)
				if i > failed || i == failed && !isSfcTx(tx) {
					require.Empty(saved, "%s: transaction %d, failed %d", name, i, failed)
				}
			}
		}

		env.store.txtraceStore = newTraceStore()
		_, err := api.Block(ctx, number)
		check("trace_block", err)

		env.store.txtraceStore = newTraceStore()
		_, err = api.Filter(ctx, ethapi.FilterArgs{FromBlock: &number, ToBlock: &number})
		check("trace_filter", err)

		if !isSfcTx(failedTx) {
			env.store.txtraceStore = newTraceStore()
			_, err = api.Transaction(ctx, failedTx.Hash())
			check("trace_transaction", err)
		}
	}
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
