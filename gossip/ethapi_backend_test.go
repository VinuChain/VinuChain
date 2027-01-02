package gossip

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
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
)

// failingReads is a database in which some reads fail.
type failingReads struct {
	ethdb.Database
	fails func(key common.Hash) bool
}

func (db failingReads) Get(key []byte) ([]byte, error) {
	if len(key) == common.HashLength && db.fails(common.BytesToHash(key)) {
		return nil, errors.New("read failed")
	}
	return db.Database.Get(key)
}

// damagedReads is a database in which some values can be read, but not decoded.
type damagedReads struct {
	ethdb.Database
	damaged func(key common.Hash) bool
}

func (db damagedReads) Get(key []byte) ([]byte, error) {
	if len(key) == common.HashLength && db.damaged(common.BytesToHash(key)) {
		return []byte{1}, nil
	}
	return db.Database.Get(key)
}

// Calls that run on the state must return an error if a database read failed.
// The state treats such a read as empty, so their result would be wrong.
func TestStateReadErrorsReachRPCClient(t *testing.T) {
	logger.SetTestMode(t)

	env := newTestEnv(2, 3)
	defer env.Close()
	api := ethapi.NewPublicBlockChainAPI(env.EthAPI)

	var (
		ctx      = context.Background()
		latest   = rpc.BlockNumberOrHashWithNumber(rpc.LatestBlockNumber)
		from     = env.Address(1)
		to       = env.Address(2)
		zero     = new(hexutil.Big)
		gasPrice = (*hexutil.Big)(big.NewInt(params.GWei))
		gas      = hexutil.Uint64(params.TxGas)
		nonce    = hexutil.Uint64(0)
		root     = common.Hash(env.store.GetBlockState().FinalizedStateRoot)
		balance  = env.State().GetBalance(from)
	)
	require.NotZero(t, balance.Sign())

	// a contract that returns the balance of the from address
	reader := common.HexToAddress("0x1234")
	code := hexutil.Bytes(append(append([]byte{0x73}, from.Bytes()...), // PUSH20 from
		0x31, 0x60, 0x00, 0x52, // BALANCE, PUSH1 0, MSTORE
		0x60, 0x20, 0x60, 0x00, 0xf3)) // PUSH1 32, PUSH1 0, RETURN
	overrides := &ethapi.StateOverride{reader: ethapi.OverrideAccount{Code: &code}}

	calls := []struct {
		name string
		want interface{} // the answer of a healthy node
		run  func() (interface{}, error)
	}{
		{"eth_call", hexutil.Bytes(common.BigToHash(balance).Bytes()), func() (interface{}, error) {
			return api.Call(ctx, ethapi.TransactionArgs{To: &reader}, latest, overrides)
		}},
		{"eth_estimateGas", hexutil.Uint64(params.TxGas), func() (interface{}, error) {
			return api.EstimateGas(ctx, ethapi.TransactionArgs{From: &from, To: &to}, &latest)
		}},
		{"eth_estimateGas with a gas price", hexutil.Uint64(params.TxGas), func() (interface{}, error) {
			return api.EstimateGas(ctx, ethapi.TransactionArgs{From: &from, To: &to, GasPrice: gasPrice}, &latest)
		}},
		{"eth_createAccessList", params.TxGas, func() (interface{}, error) {
			// everything is set, so this does not estimate the gas first
			args := ethapi.TransactionArgs{From: &from, To: &to, Gas: &gas, GasPrice: zero, Nonce: &nonce}
			_, gasUsed, vmErr, err := ethapi.AccessList(ctx, env.EthAPI, latest, args)
			require.NoError(t, vmErr)
			return gasUsed, err
		}},
	}

	databases := []struct {
		name  string
		fails func(key common.Hash) bool
		want  string // the error, if any
	}{
		{"healthy", func(common.Hash) bool { return false }, ""},
		{"failed account read", func(key common.Hash) bool { return key != root }, "getDeleteStateObject"},
		{"pruned state", func(key common.Hash) bool { return key == root }, "missing trie node"},
	}

	env.store.evm.Snaps = nil // read from the state trie
	for _, db := range databases {
		t.Run(db.name, func(t *testing.T) {
			// a new state database has nothing cached
			env.store.evm.EvmState = state.NewDatabase(failingReads{env.store.evm.EvmDb, db.fails})
			for _, call := range calls {
				t.Run(call.name, func(t *testing.T) {
					got, err := call.run()
					if db.want == "" {
						require.NoError(t, err)
						require.Equal(t, call.want, got)
					} else {
						require.ErrorContains(t, err, "missing trie node")
						require.ErrorContains(t, err, db.want)
					}
				})
			}
		})
	}
}

// Calls that use the transaction pool must return an error too if the pool
// failed to read the sender, and must work again as soon as reads do.
func TestPoolReadErrorsReachRPCClient(t *testing.T) {
	logger.SetTestMode(t)
	require := require.New(t)

	env := newTestEnv(2, 3)
	defer env.Close()

	var (
		ctx     = context.Background()
		from    = env.Address(1)
		pending = rpc.BlockNumberOrHashWithNumber(rpc.PendingBlockNumber)
		root    = common.Hash(env.store.GetBlockState().FinalizedStateRoot)
		nonce   = env.State().GetNonce(from)
		api     = ethapi.NewPublicTransactionPoolAPI(env.EthAPI, new(ethapi.AddrLocker))
		fail    atomic.Bool
	)
	raw, err := env.Transfer(1, 2, common.Big1).MarshalBinary()
	require.NoError(err)

	env.store.evm.Snaps = nil // read from the state trie
	env.store.evm.EvmState = state.NewDatabase(failingReads{env.store.evm.EvmDb, func(key common.Hash) bool {
		return fail.Load() && key != root
	}})
	config := evmcore.DefaultTxPoolConfig
	config.Journal = ""
	reader := env.Service.GetEvmStateReader()
	pool := evmcore.NewTxPool(config, reader.Config(), reader)
	defer pool.Stop()
	env.txpool = pool

	fail.Store(true)
	_, err = api.GetTransactionCount(ctx, from, pending)
	require.ErrorContains(err, "getDeleteStateObject")
	_, err = api.SendRawTransaction(ctx, raw)
	require.ErrorContains(err, "getDeleteStateObject")

	fail.Store(false)
	got, err := api.GetTransactionCount(ctx, from, pending)
	require.NoError(err)
	require.Equal(nonce, uint64(*got))
	_, err = api.SendRawTransaction(ctx, raw)
	require.NoError(err)
}

// cancelOnReceipts cancels the request when a replay reads the receipts.
type cancelOnReceipts struct {
	*EthAPIBackend
	cancel context.CancelFunc
}

func (b cancelOnReceipts) GetReceiptsByNumber(ctx context.Context, n rpc.BlockNumber) (types.Receipts, error) {
	defer b.cancel()
	return b.EthAPIBackend.GetReceiptsByNumber(ctx, n)
}

// recordErrorLogs returns the messages logged at error level from now on.
func recordErrorLogs(t *testing.T) func() []string {
	var (
		mu   sync.Mutex
		msgs []string
	)
	before := log.Root().GetHandler()
	t.Cleanup(func() { log.Root().SetHandler(before) })
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Lvl <= log.LvlError {
			mu.Lock()
			defer mu.Unlock()
			msgs = append(msgs, r.Msg)
		}
		return before.Log(r)
	}))
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), msgs...)
	}
}

// trace_* calls that replay transactions and vc_getPaybackBalance run on
// the state too. After a failed read they must return an error, and a replay
// must not save the trace of the affected transaction: it would be returned
// later as if it were right.
func TestStateReadErrorsInReplaysAndPayback(t *testing.T) {
	logger.SetTestMode(t)
	must := require.New(t)

	env := newTestEnv(2, 1)
	defer env.Close()

	// a contract that returns 2**84
	receipts, err := env.ApplyTxs(time.Second, env.Contract(1, common.Big0, "0x6c600160541b60005260206000f3600052600d6013f3"))
	must.NoError(err)
	contract := receipts[0].ContractAddress
	stake := new(big.Int).Lsh(common.Big1, 84)
	answer := hexutil.Bytes(common.BigToHash(stake).Bytes())

	// a block with a transfer and a call of the contract
	transfer := env.Transfer(1, 2, common.Big1)
	opts := env.Pay(1)
	call, err := opts.Signer(opts.From, types.NewTransaction(opts.Nonce.Uint64(), contract, common.Big0, 100000, opts.GasPrice, nil))
	must.NoError(err)
	receipts, err = env.ApplyTxs(time.Second, transfer, call)
	must.NoError(err)
	must.Equal(receipts[0].BlockNumber, receipts[1].BlockNumber)

	// read the payback stakes from the same contract
	bs, es := env.store.GetBlockState(), env.store.GetEpochState()
	es.Rules.Economy.QuotaCacheAddress = contract
	env.store.SetBlockEpochState(bs, es)

	// the payback of the previous epoch, which took 1000 seconds
	prev := es.Copy()
	prev.EpochStart = prev.PrevEpochStart + inter.Timestamp(1000*time.Second)
	env.store.SetHistoryBlockEpochState(es.Epoch-1, bs, prev)
	sfcContract, err := sfc100.NewContract(sfc.ContractAddress, env)
	must.NoError(err)
	reward, err := sfcContract.BaseRewardPerSecond(env.ReadOnly())
	must.NoError(err)
	total, err := sfcContract.TotalStake(env.ReadOnly())
	must.NoError(err)
	precision := big.NewInt(1e10)
	share := new(big.Int).Mul(stake, precision)
	share.Div(share, new(big.Int).Add(total, stake))
	payback := new(big.Int).Mul(reward, share)
	payback.Div(payback, precision)
	payback.Mul(payback, big.NewInt(1000))
	must.Positive(payback.Sign())

	var (
		ctx    = context.Background()
		number = receipts[0].BlockNumber.Uint64()
		block  = rpc.BlockNumberOrHashWithNumber(rpc.BlockNumber(number))
		parent = env.GetEvmStateReader().GetHeader(common.Hash{}, number-1).Root
		latest = common.Hash(bs.FinalizedStateRoot)
		traces = ethapi.NewPublicTxTraceAPI(env.EthAPI)
	)
	for _, root := range []common.Hash{parent, latest} {
		must.NoError(env.store.evm.EvmState.TrieDB().Commit(root, false, nil))
	}

	// the hash of the trie node that holds the account
	node := func(root common.Hash, addr common.Address) common.Hash {
		statedb, err := env.store.evm.StateDB(hash.Hash(root))
		must.NoError(err)
		proof, err := statedb.GetProof(addr)
		must.NoError(err)
		return crypto.Keccak256Hash(proof[len(proof)-1])
	}
	// while the database is healthy: subtests leave a failing one behind
	contractNode := node(parent, contract)
	failing := func(nodes ...common.Hash) func(common.Hash) bool {
		return func(key common.Hash) bool {
			for _, n := range nodes {
				if key == n {
					return true
				}
			}
			return false
		}
	}

	replays := []struct {
		name string
		txs  []*types.Transaction // the transactions in the answer
		run  func() (*[]optrace.ActionTrace, error)
	}{
		{"trace_block", []*types.Transaction{transfer, call}, func() (*[]optrace.ActionTrace, error) {
			return traces.Block(ctx, block)
		}},
		{"trace_transaction", []*types.Transaction{call}, func() (*[]optrace.ActionTrace, error) {
			return traces.Transaction(ctx, call.Hash())
		}},
		{"trace_transaction of the transfer", []*types.Transaction{transfer}, func() (*[]optrace.ActionTrace, error) {
			return traces.Transaction(ctx, transfer.Hash())
		}},
		{"trace_get", []*types.Transaction{call}, func() (*[]optrace.ActionTrace, error) {
			return traces.Get(ctx, call.Hash(), []hexutil.Uint{})
		}},
		{"trace_filter", []*types.Transaction{transfer, call}, func() (*[]optrace.ActionTrace, error) {
			return traces.Filter(ctx, ethapi.FilterArgs{FromBlock: &block, ToBlock: &block})
		}},
		{"trace_filter with a count", []*types.Transaction{transfer, call}, func() (*[]optrace.ActionTrace, error) {
			return traces.Filter(ctx, ethapi.FilterArgs{FromBlock: &block, ToBlock: &block, Count: 10})
		}},
	}

	databases := []struct {
		name         string
		fails        func(key common.Hash) bool
		replayFails  []*types.Transaction // transactions that cannot be replayed
		paybackFails bool
	}{
		{"healthy", failing(), nil, false},
		{"failed read of the contract", failing(node(parent, contract), node(latest, contract)), []*types.Transaction{call}, true},
		{"failed read of the sender", failing(node(parent, env.Address(1))), []*types.Transaction{transfer, call}, false},
		{"pruned state", failing(parent, latest), []*types.Transaction{transfer, call}, true},
	}

	env.store.evm.Snaps = nil // read from the state trie
	for _, db := range databases {
		// a new state database has nothing cached
		reset := func() {
			env.store.evm.EvmState = state.NewDatabase(failingReads{env.store.evm.EvmDb, db.fails})
			env.store.txtraceStore = txtrace.NewStore(memorydb.New())
		}
		for _, replay := range replays {
			t.Run(db.name+"/"+replay.name, func(t *testing.T) {
				reset()
				errorLogs := recordErrorLogs(t)
				got, err := replay.run()
				require := require.New(t)
				saved := func(tx *types.Transaction) []byte {
					trace, err := env.store.txtraceStore.GetTx(tx.Hash())
					require.NoError(err)
					return trace
				}
				fails := false
				for _, tx := range db.replayFails {
					require.Empty(saved(tx), "saved trace of a failed replay")
					for _, want := range replay.txs {
						fails = fails || tx == want
					}
				}
				if fails {
					require.ErrorContains(err, "missing trie node")
					require.Nil(got)
					// no false alarm about the receipt
					require.Empty(errorLogs())
					return
				}
				require.NoError(err)
				require.Len(*got, len(replay.txs))
				for i, tx := range replay.txs {
					trace := (*got)[i]
					require.Equal(tx.Hash(), trace.TransactionHash)
					require.Empty(trace.Error)
					require.NotNil(trace.Result)
					require.NotNil(trace.Result.Output)
					if tx == call {
						require.Equal(answer, *trace.Result.Output)
					} else {
						require.Empty(*trace.Result.Output)
					}
					// later requests answer from the saved trace
					want, err := json.Marshal([]optrace.ActionTrace{trace})
					require.NoError(err)
					require.JSONEq(string(want), string(saved(tx)))
				}
			})
		}
		t.Run(db.name+"/vc_getPaybackBalance", func(t *testing.T) {
			reset()
			got, err := ethapi.NewPublicPaybackAPI(env.EthAPI).GetPaybackBalance(ctx, env.Address(1), nil)
			if db.paybackFails {
				require.ErrorContains(t, err, "missing trie node")
				require.Nil(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, payback.String(), got.ToInt().String())
			}
		})
	}

	t.Run("trace_filter with a cancelled request", func(t *testing.T) {
		env.store.evm.EvmState = state.NewDatabase(env.store.evm.EvmDb)
		env.store.txtraceStore = txtrace.NewStore(memorydb.New())
		_, err := traces.Block(ctx, block) // saves the traces
		require.NoError(t, err)
		for _, tx := range []*types.Transaction{transfer, call} {
			saved, err := env.store.txtraceStore.GetTx(tx.Hash())
			require.NoError(t, err)
			require.NotEmpty(t, saved)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		got, err := traces.Filter(cancelled, ethapi.FilterArgs{FromBlock: &block, ToBlock: &block})
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
	})
	t.Run("a request that ends during a replay saves nothing", func(t *testing.T) {
		env.store.evm.EvmState = state.NewDatabase(env.store.evm.EvmDb)
		env.store.txtraceStore = txtrace.NewStore(memorydb.New())
		cancelled, cancel := context.WithCancel(ctx)
		defer cancel()
		api := ethapi.NewPublicTxTraceAPI(cancelOnReceipts{env.EthAPI, cancel})
		got, err := api.Block(cancelled, block)
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
		for _, tx := range []*types.Transaction{transfer, call} {
			saved, err := env.store.txtraceStore.GetTx(tx.Hash())
			require.NoError(t, err)
			require.Empty(t, saved)
		}
	})
	t.Run("a transaction that runs too long saves nothing", func(t *testing.T) {
		env.store.evm.EvmState = state.NewDatabase(env.store.evm.EvmDb)
		env.store.txtraceStore = txtrace.NewStore(memorydb.New())
		defer func(d time.Duration) { ethapi.ReplayTxTimeout = d }(ethapi.ReplayTxTimeout)
		ethapi.ReplayTxTimeout = 0
		got, err := traces.Block(ctx, block)
		require.ErrorContains(t, err, "timeout when replaying tx")
		require.Nil(t, got)
		for _, tx := range []*types.Transaction{transfer, call} {
			saved, err := env.store.txtraceStore.GetTx(tx.Hash())
			require.NoError(t, err)
			require.Empty(t, saved)
		}
	})
	t.Run("trace_filter with a damaged node", func(t *testing.T) {
		env.store.evm.EvmState = state.NewDatabase(damagedReads{env.store.evm.EvmDb, failing(contractNode)})
		env.store.txtraceStore = txtrace.NewStore(memorydb.New())
		got, err := traces.Filter(ctx, ethapi.FilterArgs{FromBlock: &block, ToBlock: &block})
		require.ErrorContains(t, err, "trace_filter worker crashed")
		require.Nil(t, got)
		saved, err := env.store.txtraceStore.GetTx(call.Hash())
		require.NoError(t, err)
		require.Empty(t, saved)
	})
}
