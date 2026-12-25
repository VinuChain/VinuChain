package gossip

import (
	"context"
	"errors"
	"math/big"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/logger"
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
