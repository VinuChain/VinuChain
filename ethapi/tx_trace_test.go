package ethapi

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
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

	filterWorker(0, api, context.Background(), nil, blocks, results, nil, nil, errCh)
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
	filterWorker(3, &PublicTxTraceAPI{b: crashingBackend{}}, context.Background(), nil, blocks, nil, nil, nil, errCh)

	require.Len(t, errCh, 1)
	require.EqualError(t, <-errCh, "trace_filter worker crashed")
	// other goroutines can still log, so read the records under the lock
	var crashes []*log.Record
	mu.Lock()
	for _, r := range records {
		if strings.HasPrefix(r.Msg, "trace_filter worker crashed") {
			crashes = append(crashes, r)
		}
	}
	mu.Unlock()
	require.Len(t, crashes, 1)
	require.Equal(t, log.LvlError, crashes[0].Lvl)
	require.Contains(t, crashes[0].Msg, "damaged entry")
	require.Contains(t, crashes[0].Msg, "crashingBackend.BlockByNumber")
	require.Equal(t, []interface{}{"worker", 3, "block", int64(42)}, crashes[0].Ctx)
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
	filterWorker(0, &PublicTxTraceAPI{b: &blockErrBackend{err: errors.New("block read")}}, ctx, nil, blocks, nil, nil, nil, errCh)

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
	results, done := make(chan txtrace.ActionTrace), make(chan struct{})
	go func() {
		defer close(done)
		filterWorker(0, &PublicTxTraceAPI{b: &cachedBlockBackend{block: block, cancel: cancel}}, ctx, nil, blocks,
			results, nil, nil, errCh)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		select { // release the worker, if it is still sending
		case <-results:
		case <-done:
		case <-time.After(time.Second):
		}
		t.Fatal("the worker did not stop when the request was cancelled")
	}

	require.Len(t, errCh, 1)
	require.ErrorIs(t, <-errCh, context.Canceled)
}

// A stopped worker must not read the blocks that are still queued.
func TestFilterWorkerStopped(t *testing.T) {
	blocks := make(chan rpc.BlockNumber, 1)
	blocks <- 42
	close(blocks)
	errCh := make(chan error, 1)
	stop := make(chan struct{})
	close(stop)
	// blockErrBackend would return an error if it were asked for the block
	filterWorker(0, &PublicTxTraceAPI{b: &blockErrBackend{err: errors.New("block read")}}, context.Background(), stop,
		blocks, nil, nil, nil, errCh)

	require.Empty(t, errCh)
}

func filterRange(ctx context.Context, b Backend, from, to rpc.BlockNumber) (*[]txtrace.ActionTrace, error) {
	fromBlock, toBlock := rpc.BlockNumberOrHashWithNumber(from), rpc.BlockNumberOrHashWithNumber(to)
	return NewPublicTxTraceAPI(b).Filter(ctx, FilterArgs{FromBlock: &fromBlock, ToBlock: &toBlock})
}

// contextBackend runs a function for each block that is read.
type contextBackend struct {
	Backend
	read func(context.Context, rpc.BlockNumber) error
}

func (b contextBackend) CurrentBlock() *evmcore.EvmBlock {
	return &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(1000)}}
}

func (b contextBackend) BlockByNumber(ctx context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	return nil, b.read(ctx, n)
}

// Once a block fails, trace_filter must cancel the other workers, and none of
// them may go on with the rest of the range.
func TestFilterStopsAfterAnError(t *testing.T) {
	defer func(count func() int) { filterWorkerCount = count }(filterWorkerCount)
	filterWorkerCount = func() int { return 2 }

	var read atomic.Int64
	wantErr := errors.New("db unavailable")
	sibling := make(chan struct{})
	got, err := filterRange(context.Background(), contextBackend{read: func(ctx context.Context, n rpc.BlockNumber) error {
		read.Add(1)
		switch n {
		case 1: // fails while the other worker is busy
			select {
			case <-sibling:
			case <-time.After(10 * time.Second):
				t.Error("the other worker did not start")
			}
			return wantErr
		case 2:
			close(sibling)
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
				t.Error("the other worker was not cancelled")
			}
		}
		return nil
	}}, 1, 1000)

	require.ErrorIs(t, err, wantErr)
	require.Nil(t, got)
	require.Equal(t, int64(2), read.Load())
}

// A request cancelled during its last block has no complete answer.
func TestFilterCancelledInTheLastBlock(t *testing.T) {
	for _, page := range []struct{ count, after uint }{{0, 0}, {10, 0}, {0, 1}} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		from := rpc.BlockNumberOrHashWithNumber(1)
		got, err := NewPublicTxTraceAPI(contextBackend{read: func(context.Context, rpc.BlockNumber) error {
			cancel()
			return nil
		}}).Filter(ctx, FilterArgs{FromBlock: &from, ToBlock: &from, Count: page.count, After: page.after})

		require.ErrorIs(t, err, context.Canceled, "%+v", page)
		require.Nil(t, got, "%+v", page)
	}
}

// secondBlockFails has a saved trace in its first block and no second block.
type secondBlockFails struct{ *cachedBlockBackend }

func (b secondBlockFails) BlockByNumber(_ context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	if n > 1 {
		return nil, errors.New("block read")
	}
	return b.block, nil
}

// Once the count is reached, trace_filter must not read further blocks.
func TestFilterStopsAtTheCount(t *testing.T) {
	block := &evmcore.EvmBlock{
		EvmHeader:    evmcore.EvmHeader{Number: big.NewInt(42)},
		Transactions: types.Transactions{types.NewTransaction(0, common.Address{}, common.Big0, 21000, common.Big1, nil)},
	}
	from, to := rpc.BlockNumberOrHashWithNumber(1), rpc.BlockNumberOrHashWithNumber(2)
	api := NewPublicTxTraceAPI(secondBlockFails{&cachedBlockBackend{block: block, cancel: func() {}}})

	traces, err := api.Filter(context.Background(), FilterArgs{FromBlock: &from, ToBlock: &to, Count: 1})

	require.NoError(t, err)
	require.Len(t, *traces, 1)
}

// An empty address list filters nothing, with or without a count.
func TestFilterEmptyAddressLists(t *testing.T) {
	block := &evmcore.EvmBlock{
		EvmHeader:    evmcore.EvmHeader{Number: big.NewInt(1)},
		Transactions: types.Transactions{types.NewTransaction(0, common.Address{}, common.Big0, 21000, common.Big1, nil)},
	}
	number := rpc.BlockNumberOrHashWithNumber(1)
	api := NewPublicTxTraceAPI(&cachedBlockBackend{block: block, cancel: func() {}})
	for _, count := range []uint{0, 10} {
		empty := []common.Address{}
		traces, err := api.Filter(context.Background(), FilterArgs{
			FromBlock: &number, ToBlock: &number, Count: count, FromAddress: &empty, ToAddress: &empty,
		})

		require.NoError(t, err, "count %d", count)
		require.Len(t, *traces, 1, "count %d", count)
	}
}

// An address list filters the sender or the recipient; an empty one nothing.
func TestMatchesAddresses(t *testing.T) {
	sender, recipient := common.Address{1}, common.Address{2}
	none := map[common.Address]struct{}{}
	from := map[common.Address]struct{}{sender: {}}
	to := map[common.Address]struct{}{recipient: {}}

	call := &txtrace.ActionTrace{Action: &txtrace.AddressAction{From: &sender, To: &recipient}}
	noSender := &txtrace.ActionTrace{Action: &txtrace.AddressAction{To: &recipient}}
	noRecipient := &txtrace.ActionTrace{Action: &txtrace.AddressAction{From: &sender}}
	noAction := &txtrace.ActionTrace{}

	for _, test := range []struct {
		name     string
		trace    *txtrace.ActionTrace
		from, to map[common.Address]struct{}
		want     bool
	}{
		{"no lists", call, nil, nil, true},
		{"empty lists", call, none, none, true},
		{"from", call, from, nil, true},
		{"other sender", call, to, nil, false},
		{"to", call, nil, to, true},
		{"other recipient", call, nil, from, false},
		{"both", call, from, to, true},
		{"only the sender", call, from, from, false},
		{"only the recipient", call, to, to, false},
		{"no sender", noSender, from, nil, false},
		{"no recipient", noRecipient, nil, to, false},
		{"no action, no lists", noAction, nil, nil, true},
		{"no action, from", noAction, from, nil, false},
		{"no action, to", noAction, nil, to, false},
	} {
		require.Equal(t, test.want, matchesAddresses(test.trace, test.from, test.to), test.name)
	}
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
			traces[j].TraceAddress = []uint32{uint32(i + 1), uint32(j)}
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

// trace_filter must not cut a result off at the limit and return it as if it
// were complete. With count, the caller asks for a part, of up to 10,000
// traces. (Blocks that are missing are still skipped.)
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
		{"after without count", 5, 3, 0, 6, 2},
		{"after the last trace", 5, 3, 0, 8, 0},
		{"after past the end", 5, 3, 0, 9, 0},
		{"over the limit but not after it", 6000, 4001, 0, 1, 10000},
		{"over the limit even after it", 6000, 4002, 0, 1, -1},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := NewPublicTxTraceAPI(newSavedTracesBackend(test.first, test.second))
			traces, err := api.Filter(context.Background(), FilterArgs{FromBlock: &from, ToBlock: &to, Count: test.count, After: test.after})
			if test.want < 0 {
				require.EqualError(t, err, "the filter would return more than 10000 traces: use a smaller block range, or page with count (at most 10000) and after")
				require.Nil(t, traces)
				return
			}
			require.NoError(t, err)
			require.Len(t, *traces, test.want)
			// which traces: the block and the place in it
			at := func(i int) []uint32 {
				if i < test.first {
					return []uint32{1, uint32(i)}
				}
				return []uint32{2, uint32(i - test.first)}
			}
			for i, trace := range *traces {
				require.Equal(t, at(int(test.after)+i), trace.TraceAddress, "trace %d", i)
			}
		})
	}
}

// The limit counts the traces that pass the address filter, not all of them.
func TestFilterResultCountWithAddresses(t *testing.T) {
	from, to := rpc.BlockNumberOrHashWithNumber(1), rpc.BlockNumberOrHashWithNumber(3)
	sender := common.Address{1}
	backend := newSavedTracesBackend(6000, 6000)
	for _, traces := range backend.traces {
		for j := 0; j < len(*traces); j += 1000 {
			(*traces)[j].Action = &txtrace.AddressAction{From: &sender}
		}
	}
	// above 12, so that all traces are read
	for _, test := range []struct {
		count, after uint
		want         int
	}{{0, 0, 12}, {5, 0, 5}, {20, 0, 12}, {20, 7, 5}, {0, 7, 5}} {
		traces, err := NewPublicTxTraceAPI(backend).Filter(context.Background(),
			FilterArgs{FromBlock: &from, ToBlock: &to, FromAddress: &[]common.Address{sender}, Count: test.count, After: test.after})
		require.NoError(t, err, "count %d after %d", test.count, test.after)
		require.Len(t, *traces, test.want, "count %d after %d", test.count, test.after)
	}
}

// overLimitBackend has more traces than the limit in its first block, holds
// the second block until its request is cancelled, and has empty blocks after.
type overLimitBackend struct {
	*savedTracesBackend
	t       *testing.T
	read    *atomic.Int64
	sibling chan struct{}
}

func (b overLimitBackend) CurrentBlock() *evmcore.EvmBlock {
	return &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(1000)}}
}

func (b overLimitBackend) BlockByNumber(ctx context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	b.read.Add(1)
	switch n {
	case 1:
		select {
		case <-b.sibling:
		case <-time.After(10 * time.Second):
			b.t.Error("the other worker did not start")
		}
		return b.blocks[0], nil
	case 2:
		close(b.sibling)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			b.t.Error("the other worker was not cancelled")
		}
	}
	return b.blocks[2], nil
}

// Too many results end the replays that run and leave the rest of the range.
func TestFilterStopsAfterTheLimit(t *testing.T) {
	defer func(count func() int) { filterWorkerCount = count }(filterWorkerCount)
	filterWorkerCount = func() int { return 2 }

	// far more than the limit, so that it is passed while the block is sent
	backend := overLimitBackend{newSavedTracesBackend(20000, 0), t, new(atomic.Int64), make(chan struct{})}
	got, err := filterRange(context.Background(), backend, 1, 1000)

	require.ErrorIs(t, err, errTooManyTraces)
	require.Nil(t, got)
	require.Equal(t, int64(2), backend.read.Load())
}

// fourthBlockFails has an empty third block that takes a while to read, so
// that all traces arrive before the next read, and fails to read the fourth.
type fourthBlockFails struct{ *savedTracesBackend }

func (b fourthBlockFails) CurrentBlock() *evmcore.EvmBlock {
	return &evmcore.EvmBlock{EvmHeader: evmcore.EvmHeader{Number: big.NewInt(4)}}
}

func (b fourthBlockFails) BlockByNumber(ctx context.Context, n rpc.BlockNumber) (*evmcore.EvmBlock, error) {
	switch n {
	case 3:
		time.Sleep(200 * time.Millisecond)
	case 4:
		return nil, errors.New("block read")
	}
	return b.savedTracesBackend.BlockByNumber(ctx, n)
}

// Exactly 10,000 results don't end the range: a later block that fails still
// fails the request, unless count asked for no more than those.
func TestFilterFailureAfterTheLimit(t *testing.T) {
	defer func(count func() int) { filterWorkerCount = count }(filterWorkerCount)
	filterWorkerCount = func() int { return 1 }

	from, to := rpc.BlockNumberOrHashWithNumber(1), rpc.BlockNumberOrHashWithNumber(4)
	for _, test := range []struct {
		second       int
		count, after uint
	}{{4000, 0, 0}, {4000, 10000, 0}, {4000, 10001, 0}, {4001, 0, 1}} {
		api := NewPublicTxTraceAPI(fourthBlockFails{newSavedTracesBackend(6000, test.second)})
		traces, err := api.Filter(context.Background(), FilterArgs{FromBlock: &from, ToBlock: &to, Count: test.count, After: test.after})
		if test.count == 10000 {
			require.NoError(t, err)
			require.Len(t, *traces, 10000)
			continue
		}
		require.ErrorContains(t, err, "block read", "%+v", test)
		require.Nil(t, traces, "%+v", test)
	}
}
