// Copyright 2015 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package ethapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"runtime/debug"
	"sort"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/txtrace"
)

// ErrNoTraceStore means a node has no transaction trace store configured, so a
// replayed trace can't be saved. It is expected on such a node, unlike a real
// save failure.
var ErrNoTraceStore = errors.New("transaction trace store is not initialized")

// ErrGenesisBlock means that a block came with the node's genesis without a
// recorded epoch, so it can't be replayed. Its trace entries say so instead.
var ErrGenesisBlock = errors.New("a genesis block without a recorded epoch can't be replayed")

// PublicTxTraceAPI provides an API to access transaction tracing.
type PublicTxTraceAPI struct {
	b Backend
}

// NewPublicTxTraceAPI creates a new transaction trace API.
func NewPublicTxTraceAPI(b Backend) *PublicTxTraceAPI {
	return &PublicTxTraceAPI{b}
}

func (s *PublicTxTraceAPI) currentTraceBlock() (*evmcore.EvmBlock, error) {
	head := s.b.CurrentBlock()
	if head == nil || head.Number == nil || !head.Number.IsUint64() {
		return nil, errors.New("current block unavailable")
	}
	return head, nil
}

// traceBlock returns the traces of the block's transactions, or only of txHash.
// It replays the block for those without a saved trace, and saves them.
func (s *PublicTxTraceAPI) traceBlock(ctx context.Context, block *evmcore.EvmBlock, txHash *common.Hash, traceIndex *[]hexutil.Uint) (*[]txtrace.ActionTrace, error) {
	if block == nil || block.Number == nil || block.NumberU64() == 0 {
		return nil, fmt.Errorf("invalid block for tracing")
	}
	if latest, err := s.currentTraceBlock(); err != nil {
		return nil, err
	} else if latest.Number.Cmp(block.Number) < 0 {
		return nil, fmt.Errorf("invalid block %v for tracing, current block is %v", block.Number, latest.Number)
	}

	traces := make([]*[]txtrace.ActionTrace, len(block.Transactions))
	missing, replay := make([]bool, len(block.Transactions)), false
	for i, tx := range block.Transactions {
		if txHash != nil && *txHash != tx.Hash() {
			continue
		}
		var err error
		if traces[i], err = s.b.TxTraceByHash(ctx, tx.Hash()); err != nil {
			return nil, err
		}
		if traces[i] == nil {
			missing[i], replay = true, true
		}
	}
	if replay {
		number := rpc.BlockNumber(block.Number.Int64())
		receipts, err := s.b.GetReceiptsByNumber(ctx, number)
		if err != nil {
			return nil, fmt.Errorf("cannot get receipts for block %d, error: %w", number, err)
		}
		if len(receipts) != len(block.Transactions) {
			return nil, fmt.Errorf("receipt count mismatch for block %d: %d txs but %d receipts", number, len(block.Transactions), len(receipts))
		}
		replayed, err := s.replayBlock(ctx, block, receipts, missing)
		genesis := errors.Is(err, ErrGenesisBlock)
		if genesis {
			replayed = genesisTraces(block)
		} else if err != nil {
			return nil, err
		}
		for i, tx := range block.Transactions {
			if !missing[i] {
				continue
			}
			traces[i] = replayed[i]
			if genesis || ctx.Err() != nil {
				// A genesis entry isn't a trace, so it isn't saved.
				// Nothing is saved either once the request's time limit has
				// passed or it was cancelled: don't pay for marshalling and
				// writing that late.
				// TxTraceSave checks that for each save too. The other traces
				// still belong in the answer.
				continue
			}
			if data, err := json.Marshal(replayed[i]); err != nil {
				log.Error("Cannot marshal tx traces for storage", "txHash", tx.Hash(), "err", err)
			} else if err := s.b.TxTraceSave(ctx, tx.Hash(), data); errors.Is(err, ErrNoTraceStore) {
				log.Debug("Cannot save tx trace: no trace store", "txHash", tx.Hash())
			} else if err != nil && ctx.Err() == nil {
				log.Error("Cannot save tx trace to store", "txHash", tx.Hash(), "err", err)
			}
		}
	}

	callTrace := txtrace.CallTrace{
		Actions: make([]txtrace.ActionTrace, 0),
	}
	for _, txTraces := range traces {
		if txTraces != nil {
			callTrace.AddTraces(txTraces, traceIndex)
		}
	}

	if len(callTrace.Actions) == 0 {
		if traceIndex != nil || txHash != nil {
			return nil, nil
		}
		emptyTrace := txtrace.CallTrace{
			Actions: make([]txtrace.ActionTrace, 0),
		}
		blockTrace := txtrace.NewActionTrace(block.Hash, *block.Number, common.Hash{}, 0, "empty")
		txAction := txtrace.NewAddressAction(&common.Address{}, 0, []byte{}, nil, hexutil.Big{}, nil)
		blockTrace.Action = txAction
		blockTrace.Error = "Empty block"
		emptyTrace.AddTrace(blockTrace)
		return &emptyTrace.Actions, nil
	}

	return &callTrace.Actions, nil
}

// genesisTraces returns an error entry for each transaction of a genesis block
// that can't be replayed.
func genesisTraces(block *evmcore.EvmBlock) []*[]txtrace.ActionTrace {
	res := make([]*[]txtrace.ActionTrace, len(block.Transactions))
	for i, tx := range block.Transactions {
		trace := txtrace.GetErrorTrace(block.Hash, *block.Number, nil, tx.To(), tx.Hash(), uint64(i), ErrGenesisBlock)
		res[i] = &[]txtrace.ActionTrace{*trace}
	}
	return res
}

// Block implements trace_block: returns all transaction traces in the given block.
func (s *PublicTxTraceAPI) Block(ctx context.Context, numberOrHash rpc.BlockNumberOrHash) (*[]txtrace.ActionTrace, error) {
	blockNr, _ := numberOrHash.Number()
	defer func(start time.Time) {
		log.Debug("Executing trace_block call finished", "blockNr", blockNr.Int64(), "runtime", time.Since(start))
	}(time.Now())
	block, err := s.b.BlockByNumber(ctx, blockNr)
	if err != nil {
		log.Debug("Cannot get block from db", "blockNr", blockNr)
		return nil, err
	}
	return s.traceBlock(ctx, block, nil, nil)
}

// Transaction implements trace_transaction: returns traces for a single transaction.
func (s *PublicTxTraceAPI) Transaction(ctx context.Context, hash common.Hash) (*[]txtrace.ActionTrace, error) {
	defer func(start time.Time) {
		log.Debug("Executing trace_transaction call finished", "txHash", hash.String(), "runtime", time.Since(start))
	}(time.Now())
	return s.traceTxHash(ctx, hash, nil)
}

// Get implements trace_get: returns the trace at the specified index position.
func (s *PublicTxTraceAPI) Get(ctx context.Context, hash common.Hash, traceIndex []hexutil.Uint) (*[]txtrace.ActionTrace, error) {
	defer func(start time.Time) {
		log.Debug("Executing trace_get call finished", "txHash", hash.String(), "index", traceIndex, "runtime", time.Since(start))
	}(time.Now())
	return s.traceTxHash(ctx, hash, &traceIndex)
}

func (s *PublicTxTraceAPI) traceTxHash(ctx context.Context, hash common.Hash, traceIndex *[]hexutil.Uint) (*[]txtrace.ActionTrace, error) {
	tx, blockNumber, _, _ := s.b.GetTransaction(ctx, hash)
	if tx == nil {
		return nil, fmt.Errorf("transaction not found: %s", hash.Hex())
	}
	blkNr := rpc.BlockNumber(blockNumber)
	block, err := s.b.BlockByNumber(ctx, blkNr)
	if err != nil {
		log.Debug("Cannot get block from db", "blockNr", blkNr)
		return nil, err
	}
	callTrace := txtrace.CallTrace{
		Actions: make([]txtrace.ActionTrace, 0),
	}
	traces, err := s.b.TxTraceByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	if traces != nil {
		callTrace.AddTraces(traces, traceIndex)
	}
	if len(callTrace.Actions) != 0 {
		return &callTrace.Actions, nil
	}
	return s.traceBlock(ctx, block, &hash, traceIndex)
}

// FilterArgs represents the arguments for specifying trace targets.
type FilterArgs struct {
	FromAddress *[]common.Address      `json:"fromAddress"`
	ToAddress   *[]common.Address      `json:"toAddress"`
	FromBlock   *rpc.BlockNumberOrHash `json:"fromBlock"`
	ToBlock     *rpc.BlockNumberOrHash `json:"toBlock"`
	After       uint                   `json:"after"`
	Count       uint                   `json:"count"`
}

// maxFilterTraceAddresses is the maximum number of addresses allowed in a
// trace_filter fromAddress or toAddress list. Large lists cause unbounded
// map allocations before any block data is read.
const maxFilterTraceAddresses = 1000

// maxFilterResultCount is the most traces that one trace_filter call returns.
const maxFilterResultCount = 10000

var errTooManyTraces = fmt.Errorf("the filter would return more than %[1]d traces: use a smaller block range, or page with count (at most %[1]d) and after", maxFilterResultCount)

// validateFilterArgs returns an error if any address list exceeds the cap.
func validateFilterArgs(args FilterArgs) error {
	if args.FromAddress != nil && len(*args.FromAddress) > maxFilterTraceAddresses {
		return fmt.Errorf("fromAddress list too large: %d addresses, maximum is %d", len(*args.FromAddress), maxFilterTraceAddresses)
	}
	if args.ToAddress != nil && len(*args.ToAddress) > maxFilterTraceAddresses {
		return fmt.Errorf("toAddress list too large: %d addresses, maximum is %d", len(*args.ToAddress), maxFilterTraceAddresses)
	}
	return nil
}

// Filter implements trace_filter: returns traces matching the filter criteria.
func (s *PublicTxTraceAPI) Filter(ctx context.Context, args FilterArgs) (*[]txtrace.ActionTrace, error) {
	if err := validateFilterArgs(args); err != nil {
		return nil, err
	}

	defer func(start time.Time) {
		var data []interface{}
		if args.FromBlock != nil && args.FromBlock.BlockNumber != nil {
			data = append(data, "fromBlock", args.FromBlock.BlockNumber.Int64())
		}
		if args.ToBlock != nil && args.ToBlock.BlockNumber != nil {
			data = append(data, "toBlock", args.ToBlock.BlockNumber.Int64())
		}
		data = append(data, "time", time.Since(start))
		log.Debug("Executing trace_filter call finished", data...)
	}(time.Now())

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Resolve both endpoints against one snapshot of the available chain.
	current, err := s.currentTraceBlock()
	if err != nil {
		return nil, err
	}
	head := rpc.BlockNumber(min(current.NumberU64(), uint64(math.MaxInt64)))
	resolve := func(arg *rpc.BlockNumberOrHash, fallback rpc.BlockNumber) rpc.BlockNumber {
		if arg == nil || arg.BlockNumber == nil {
			return fallback
		}
		if n := *arg.BlockNumber; n == rpc.LatestBlockNumber || n == rpc.PendingBlockNumber {
			return head
		}
		return *arg.BlockNumber
	}
	fromBlock, toBlock := resolve(args.FromBlock, rpc.EarliestBlockNumber), resolve(args.ToBlock, head)
	if fromBlock < 0 || toBlock < 0 {
		return nil, errors.New("invalid block number")
	}
	// Keep the limit on the requested range, including any future blocks.
	const maxFilterBlockRange = 1000
	if toBlock > fromBlock && uint64(toBlock-fromBlock) >= maxFilterBlockRange {
		return nil, fmt.Errorf("block range too large: %d blocks requested, maximum is %d", uint64(toBlock-fromBlock)+1, maxFilterBlockRange)
	}
	toBlock = min(toBlock, head)
	if fromBlock > toBlock {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &[]txtrace.ActionTrace{}, nil
	}
	// Iterate over at most 1000 offsets.
	blockCount := toBlock - fromBlock + 1

	var mainErr error
	var traceAdded, traceCount uint
	var fromAddresses, toAddresses map[common.Address]struct{}
	if args.FromAddress != nil {
		fromAddresses = make(map[common.Address]struct{})
		for _, addr := range *args.FromAddress {
			fromAddresses[addr] = struct{}{}
		}
	}
	if args.ToAddress != nil {
		toAddresses = make(map[common.Address]struct{})
		for _, addr := range *args.ToAddress {
			toAddresses[addr] = struct{}{}
		}
	}

	callTrace := txtrace.CallTrace{
		Actions: make([]txtrace.ActionTrace, 0),
	}

	// Blocks are replayed in parallel only when neither count nor after is set:
	// both count traces in the order of the blocks.
	if args.Count == 0 && args.After == 0 {
		workerCount := filterWorkerCount()
		blocks := make(chan rpc.BlockNumber, workerCount)
		results := make(chan txtrace.ActionTrace, workerCount*64)

		// Producer runs in its own goroutine so workers breaking early
		// doesn't deadlock the caller.
		stopProducer := make(chan struct{})
		go func() {
			defer close(blocks)
			for offset := range blockCount {
				// select picks at random when both are ready
				select {
				case <-stopProducer:
					return
				default:
				}
				select {
				case blocks <- fromBlock + offset:
				case <-stopProducer:
					return
				}
			}
		}()

		var stopOnce sync.Once
		stopAll := func() { stopOnce.Do(func() { close(stopProducer) }) }

		// cancelled when a worker fails or there are too many results, so that
		// the other replays stop too
		workerCtx, cancelWorkers := context.WithCancel(ctx)
		defer cancelWorkers()

		workerErrCh := make(chan error, workerCount)
		var wg sync.WaitGroup
		for w := 0; w < workerCount; w++ {
			wg.Add(1)
			wId := w
			go func() {
				defer wg.Done()
				filterWorker(wId, s, workerCtx, stopProducer, blocks, results, fromAddresses, toAddresses, workerErrCh)
				// The request fails if any worker failed, so don't replay the rest.
				// Errors are only read after all workers are done. The first one
				// was sent before the others were cancelled.
				if len(workerErrCh) > 0 {
					stopAll()
					cancelWorkers()
				}
			}()
		}

		tooMany := false
		var wgResult sync.WaitGroup
		wgResult.Add(1)
		go func() {
			defer wgResult.Done()
			for trace := range results {
				if len(callTrace.Actions) == maxFilterResultCount {
					tooMany = true
					stopAll()
					cancelWorkers()
					for range results {
					}
					return
				}
				callTrace.AddTrace(&trace)
			}
		}()

		wg.Wait()
		stopAll()
		close(results)
		wgResult.Wait()
		close(workerErrCh)
		if tooMany {
			return nil, errTooManyTraces
		}
		for err := range workerErrCh {
			if mainErr == nil {
				mainErr = err
			}
		}
		sort.SliceStable(callTrace.Actions, func(i, j int) bool {
			bi := callTrace.Actions[i].BlockNumber.Uint64()
			bj := callTrace.Actions[j].BlockNumber.Uint64()
			if bi != bj {
				return bi < bj
			}
			return callTrace.Actions[i].TransactionPosition < callTrace.Actions[j].TransactionPosition
		})
	} else {
	blocks:
		for offset := range blockCount {
			select {
			case <-ctx.Done():
				mainErr = ctx.Err()
				break blocks
			default:
			}
			block, err := s.b.BlockByNumber(ctx, fromBlock+offset)
			if err != nil {
				mainErr = err
				break
			}
			if block != nil && block.Transactions.Len() > 0 {
				traces, err := s.traceBlock(ctx, block, nil, nil)
				if err != nil {
					mainErr = err
					break
				}
				for _, trace := range *traces {
					if matchesAddresses(&trace, fromAddresses, toAddresses) {
						if traceCount >= args.After {
							if traceAdded == maxFilterResultCount {
								return nil, errTooManyTraces
							}
							callTrace.AddTrace(&trace)
							traceAdded++
						}
						traceCount++
						if args.Count != 0 && traceAdded == args.Count {
							break blocks // don't read blocks that the answer doesn't need
						}
					}
				}
			}
		}
	}

	// The time can run out inside the last block, which leaves the answer
	// incomplete.
	if mainErr == nil {
		mainErr = ctx.Err()
	}
	if mainErr != nil {
		return nil, mainErr
	}

	return &callTrace.Actions, nil
}

// filterWorkerCount is the number of blocks that trace_filter replays at once.
// Tests set it.
var filterWorkerCount = func() int {
	if n := runtime.NumCPU() / 2; n > 1 {
		return n
	}
	return 1
}

func filterWorker(id int,
	s *PublicTxTraceAPI,
	ctx context.Context,
	stop <-chan struct{}, // closed once the rest of the range isn't needed
	blocks <-chan rpc.BlockNumber,
	results chan<- txtrace.ActionTrace,
	fromAddresses map[common.Address]struct{},
	toAddresses map[common.Address]struct{},
	errCh chan<- error) {

	var current rpc.BlockNumber
	defer func() {
		if r := recover(); r != nil {
			log.Error(fmt.Sprintf("trace_filter worker crashed: %v\n%s", r, debug.Stack()), "worker", id, "block", current.Int64())
			// the worker's blocks are missing from the result
			select {
			case errCh <- errors.New("trace_filter worker crashed"):
			default:
			}
		}
	}()

	for i := range blocks {
		current = i
		// Skip the queued blocks. Closing stop doesn't interrupt a replay that
		// runs; a failure or too many results also cancel ctx, which does.
		select {
		case <-stop:
			return
		default:
		}
		if err := ctx.Err(); err != nil {
			select {
			case errCh <- err:
			default:
			}
			return
		}
		block, err := s.b.BlockByNumber(ctx, i)
		if err != nil {
			select {
			case errCh <- err:
			default:
			}
			return
		}
		if block != nil && block.Transactions.Len() > 0 {
			traces, err := s.traceBlock(ctx, block, nil, nil)
			if err != nil {
				select {
				case errCh <- err:
				default:
				}
				return
			}
			for _, trace := range *traces {
				if matchesAddresses(&trace, fromAddresses, toAddresses) {
					select {
					case results <- trace:
					case <-ctx.Done():
						select {
						case errCh <- ctx.Err():
						default:
						}
						return
					}
				}
			}
		}
	}
}

// matchesAddresses returns whether the trace passes the address filters. An
// empty list filters nothing. A trace without an action passes only when
// nothing is filtered.
func matchesAddresses(trace *txtrace.ActionTrace, from, to map[common.Address]struct{}) bool {
	if len(from) == 0 && len(to) == 0 {
		return true
	}
	if trace.Action == nil {
		return false
	}
	in := func(address *common.Address, list map[common.Address]struct{}) bool {
		if len(list) == 0 {
			return true
		}
		if address == nil {
			return false
		}
		_, ok := list[*address]
		return ok
	}
	return in(trace.Action.From, from) && in(trace.Action.To, to)
}
