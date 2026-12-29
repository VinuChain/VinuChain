package ethapi

import (
	"context"
	"errors"
	"math/big"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/params"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/txtrace"
)

// blockErrBackend is a minimal Backend stub that returns a fixed error from
// BlockByNumber and panics if any other method is called. It is only safe to
// use in filterWorker tests where BlockByNumber is the first (and only) call
// before the worker returns on error.
type blockErrBackend struct {
	Backend // nil — satisfies interface; panics if any other method is called
	err     error
}

func (b *blockErrBackend) BlockByNumber(_ context.Context, _ rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return nil, b.err
}

// TestFilterWorker_PropagatesBlockError verifies that a BlockByNumber failure
// inside filterWorker is sent on errCh rather than silently discarded.
func TestFilterWorker_PropagatesBlockError(t *testing.T) {
	wantErr := errors.New("db unavailable")
	api := &PublicTxTraceAPI{b: &blockErrBackend{err: wantErr}}

	blocks := make(chan rpc.BlockNumber, 1)
	blocks <- rpc.BlockNumber(42)
	close(blocks)

	results := make(chan txtrace.ActionTrace, 1)
	errCh := make(chan error, 1)

	filterWorker(0, api, context.Background(), blocks, results, nil, nil, errCh)
	close(results)

	select {
	case got := <-errCh:
		if got != wantErr {
			t.Fatalf("expected %v, got %v", wantErr, got)
		}
	default:
		t.Fatal("filterWorker swallowed the BlockByNumber error: errCh is empty")
	}
}

// crashingBackend crashes in BlockByNumber.
type crashingBackend struct{ Backend }

func (crashingBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	panic("damaged entry")
}

// A crashed worker must return an error, and must log where it crashed.
func TestFilterWorkerCrash(t *testing.T) {
	var (
		mu      sync.Mutex
		records []*log.Record
	)
	defer log.Root().SetHandler(log.Root().GetHandler())
	log.Root().SetHandler(log.FuncHandler(func(r *log.Record) error {
		mu.Lock()
		defer mu.Unlock()
		records = append(records, r)
		return nil
	}))

	blocks := make(chan rpc.BlockNumber, 1)
	blocks <- 42
	close(blocks)
	errCh := make(chan error, 1)
	filterWorker(3, &PublicTxTraceAPI{b: crashingBackend{}}, context.Background(), blocks, nil, nil, nil, errCh)

	require.Len(t, errCh, 1)
	require.EqualError(t, <-errCh, "trace_filter worker crashed")
	require.Len(t, records, 1)
	require.Equal(t, log.LvlError, records[0].Lvl)
	require.Contains(t, records[0].Msg, "damaged entry")
	require.Contains(t, records[0].Msg, "crashingBackend.BlockByNumber")
	require.Equal(t, []interface{}{"worker", 3, "block", int64(42)}, records[0].Ctx)
}

// A cancelled request must not read any more blocks.
func TestFilterWorkerCancelled(t *testing.T) {
	blocks := make(chan rpc.BlockNumber, 1)
	blocks <- 42
	close(blocks)
	errCh := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// blockErrBackend would return its own error if it were asked for the block
	filterWorker(0, &PublicTxTraceAPI{b: &blockErrBackend{err: errors.New("block read")}}, ctx, blocks, nil, nil, nil, errCh)

	require.Len(t, errCh, 1)
	require.ErrorIs(t, <-errCh, context.Canceled)
}

// cachedBlockBackend has one block with one transaction and its saved trace.
// Reading the trace cancels the request.
type cachedBlockBackend struct {
	Backend
	block  *evmcore.EvmBlock
	cancel context.CancelFunc
}

func (b *cachedBlockBackend) BlockByNumber(context.Context, rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return b.block, nil
}
func (b *cachedBlockBackend) CurrentBlock() *evmcore.EvmBlock  { return b.block }
func (b *cachedBlockBackend) ChainConfig() *params.ChainConfig { return params.TestChainConfig }
func (b *cachedBlockBackend) GetBlockContext(_ *evmcore.EvmHeader) vm.BlockContext {
	return vm.BlockContext{}
}
func (b *cachedBlockBackend) TxTraceByHash(context.Context, common.Hash) (*[]txtrace.ActionTrace, error) {
	b.cancel()
	return &[]txtrace.ActionTrace{{}}, nil
}

// A worker that waits to hand over a trace must stop when the request is
// cancelled.
func TestFilterWorkerCancelledWhileSending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	block := &evmcore.EvmBlock{
		EvmHeader:    evmcore.EvmHeader{Number: big.NewInt(42)},
		Transactions: types.Transactions{types.NewTransaction(0, common.Address{}, common.Big0, 21000, common.Big1, nil)},
	}
	blocks := make(chan rpc.BlockNumber, 1)
	blocks <- 42
	close(blocks)
	errCh := make(chan error, 1)
	// nobody receives the results
	filterWorker(0, &PublicTxTraceAPI{b: &cachedBlockBackend{block: block, cancel: cancel}}, ctx, blocks,
		make(chan txtrace.ActionTrace), nil, nil, errCh)

	require.Len(t, errCh, 1)
	require.ErrorIs(t, <-errCh, context.Canceled)
}

// rangeBackend runs a function for each block that is read.
type rangeBackend struct {
	Backend
	read func(rpc.BlockNumber) error
}

func (b rangeBackend) BlockByNumber(_ context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return nil, b.read(n)
}

func filterRange(ctx context.Context, b Backend, from, to rpc.BlockNumber) error {
	fromBlock, toBlock := rpc.BlockNumberOrHashWithNumber(from), rpc.BlockNumberOrHashWithNumber(to)
	_, err := NewPublicTxTraceAPI(b).Filter(ctx, FilterArgs{FromBlock: &fromBlock, ToBlock: &toBlock})
	return err
}

// Once a block fails, trace_filter must not go on with the rest of the range.
func TestFilterStopsAfterAnError(t *testing.T) {
	var read atomic.Int64
	wantErr := errors.New("db unavailable")
	err := filterRange(context.Background(), rangeBackend{read: func(n rpc.BlockNumber) error {
		read.Add(1)
		if n == 1 {
			return wantErr
		}
		time.Sleep(time.Millisecond)
		return nil
	}}, 1, 1000)

	require.ErrorIs(t, err, wantErr)
	require.Less(t, read.Load(), int64(500))
}

// A request cancelled during its last block has no complete answer.
func TestFilterCancelledInTheLastBlock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := filterRange(ctx, rangeBackend{read: func(rpc.BlockNumber) error {
		cancel()
		return nil
	}}, 1, 1)

	require.ErrorIs(t, err, context.Canceled)
}

// receiptMismatchBackend is a minimal Backend stub for TestTraceBlock_ReceiptCountMismatch.
// It returns a block with one transaction but zero receipts, to trigger the
// receipts[i] bounds check in traceBlock.
type receiptMismatchBackend struct {
	Backend // nil embedded — panics on any uncovered method
	block   *evmcore.EvmBlock
	stateDB *state.StateDB
}

func (b *receiptMismatchBackend) CurrentBlock() *evmcore.EvmBlock  { return b.block }
func (b *receiptMismatchBackend) ChainConfig() *params.ChainConfig { return params.TestChainConfig }
func (b *receiptMismatchBackend) TxTraceByHash(_ context.Context, _ common.Hash) (*[]txtrace.ActionTrace, error) {
	return nil, nil
}
func (b *receiptMismatchBackend) StateAndHeaderByNumberOrHash(_ context.Context, _ rpc.BlockNumberOrHash) (*state.StateDB, *evmcore.EvmHeader, error) {
	return b.stateDB, nil, nil
}
func (b *receiptMismatchBackend) GetReceiptsByNumber(_ context.Context, _ rpc.BlockNumber) (types.Receipts, error) {
	return types.Receipts{}, nil // 0 receipts vs 1 tx in the block — mismatch
}

// TestTraceBlock_ReceiptCountMismatch verifies that traceBlock returns an error
// (not a panic) when GetReceiptsByNumber returns fewer receipts than the block
// has transactions. This guards against DB inconsistency causing an index panic.
func TestTraceBlock_ReceiptCountMismatch(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	stateDB, err := state.New(common.Hash{}, state.NewDatabase(db), nil)
	if err != nil {
		t.Fatalf("state.New: %v", err)
	}

	// Sign the tx so that tx.AsMessage succeeds and the code reaches receipts[i].
	key, _ := crypto.GenerateKey()
	signer := types.MakeSigner(params.TestChainConfig, big.NewInt(10))
	tx, _ := types.SignTx(
		types.NewTransaction(0, common.Address{1}, big.NewInt(0), 21000, big.NewInt(1), nil),
		signer, key,
	)
	block := &evmcore.EvmBlock{
		EvmHeader: evmcore.EvmHeader{
			Number: big.NewInt(10),
		},
		Transactions: types.Transactions{tx},
	}

	backend := &receiptMismatchBackend{block: block, stateDB: stateDB}
	api := &PublicTxTraceAPI{b: backend}

	_, traceErr := api.traceBlock(context.Background(), block, nil, nil)
	if traceErr == nil {
		t.Fatal("expected error for receipt count mismatch, got nil")
	}
}

// TestFilterArgs_AddressCap verifies that validateFilterArgs rejects fromAddress
// and toAddress slices that exceed maxFilterAddresses.
func TestFilterArgs_AddressCap(t *testing.T) {
	makeAddrs := func(n int) *[]common.Address {
		addrs := make([]common.Address, n)
		return &addrs
	}

	tests := []struct {
		name    string
		args    FilterArgs
		wantErr bool
	}{
		{
			name:    "nil addresses allowed",
			args:    FilterArgs{},
			wantErr: false,
		},
		{
			name:    "single fromAddress allowed",
			args:    FilterArgs{FromAddress: makeAddrs(1)},
			wantErr: false,
		},
		{
			name:    "exactly maxFilterAddresses fromAddresses allowed",
			args:    FilterArgs{FromAddress: makeAddrs(maxFilterTraceAddresses)},
			wantErr: false,
		},
		{
			name:    "one over maxFilterAddresses fromAddresses rejected",
			args:    FilterArgs{FromAddress: makeAddrs(maxFilterTraceAddresses + 1)},
			wantErr: true,
		},
		{
			name:    "exactly maxFilterAddresses toAddresses allowed",
			args:    FilterArgs{ToAddress: makeAddrs(maxFilterTraceAddresses)},
			wantErr: false,
		},
		{
			name:    "one over maxFilterAddresses toAddresses rejected",
			args:    FilterArgs{ToAddress: makeAddrs(maxFilterTraceAddresses + 1)},
			wantErr: true,
		},
		{
			name:    "both at max allowed",
			args:    FilterArgs{FromAddress: makeAddrs(maxFilterTraceAddresses), ToAddress: makeAddrs(maxFilterTraceAddresses)},
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateFilterArgs(tc.args)
			if tc.wantErr && err == nil {
				t.Errorf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

// savedTracesBackend has two blocks with saved traces, and a third empty one.
type savedTracesBackend struct {
	Backend // nil — panics on any uncovered method
	blocks  [3]*evmcore.EvmBlock
	traces  map[common.Hash]*[]txtrace.ActionTrace
}

func newSavedTracesBackend(first, second int) *savedTracesBackend {
	b := &savedTracesBackend{traces: make(map[common.Hash]*[]txtrace.ActionTrace)}
	for i := range b.blocks {
		number := big.NewInt(int64(i + 1))
		b.blocks[i] = &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: number}}
		if i == 2 {
			break
		}
		tx := types.NewTransaction(uint64(i), common.Address{}, new(big.Int), 0, new(big.Int), nil)
		b.blocks[i].Transactions = types.Transactions{tx}
		traces := make([]txtrace.ActionTrace, []int{first, second}[i])
		for j := range traces {
			traces[j].BlockNumber = *number
		}
		b.traces[tx.Hash()] = &traces
	}
	return b
}

func (b *savedTracesBackend) CurrentBlock() *evmcore.EvmBlock { return b.blocks[2] }
func (b *savedTracesBackend) BlockByNumber(_ context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return b.blocks[n-1], nil
}
func (b *savedTracesBackend) TxTraceByHash(_ context.Context, hash common.Hash) (*[]txtrace.ActionTrace, error) {
	return b.traces[hash], nil
}

// trace_filter must return all matching traces or an error, never a part of
// them. With count, the caller asks for a part, of up to 10,000 traces.
func TestFilterResultCount(t *testing.T) {
	from, to := rpc.BlockNumberOrHashWithNumber(1), rpc.BlockNumberOrHashWithNumber(3)
	for _, test := range []struct {
		name          string
		first, second int
		count, after  uint
		want          int // -1 for an error
	}{
		{"at the limit", 6000, 4000, 0, 0, 10000},
		{"over the limit", 6000, 4001, 0, 0, -1},
		{"one block over the limit", 10001, 1, 0, 0, -1},
		{"with count", 6000, 4001, 7000, 0, 7000},
		{"count at the limit", 6000, 4001, 10000, 0, 10000},
		{"count over the limit", 6000, 4001, 10001, 0, -1},
		{"large count, few traces", 6000, 4000, 1000000, 0, 10000},
		{"large count with after", 6000, 4001, 1000000, 1, 10000},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := NewPublicTxTraceAPI(newSavedTracesBackend(test.first, test.second))
			traces, err := api.Filter(context.Background(), FilterArgs{FromBlock: &from, ToBlock: &to, Count: test.count, After: test.after})
			if test.want < 0 {
				require.EqualError(t, err, "more than 10000 traces match the filter, use a smaller block range, or a smaller count with after")
				require.Nil(t, traces)
				return
			}
			require.NoError(t, err)
			require.Len(t, *traces, test.want)
		})
	}
}
