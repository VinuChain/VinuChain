package ethapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
	"github.com/Fantom-foundation/go-opera/txtrace"
	"github.com/Fantom-foundation/go-opera/utils/signers/gsignercache"
)

// errReplayMismatch means that a replay didn't do what the block did.
var errReplayMismatch = errors.New("state mismatch")

// BlockReplay is what a replay needs to run the transactions of a block as
// block processing did.
type BlockReplay struct {
	Txs      []ReplayTx
	VMConfig vm.Config
	// Conditions are the distinct ways in which a release could have processed
	// this block. Away from a recorded upgrade there is only one. Close to one,
	// the block doesn't say which release ran it, so every one of them is tried.
	Conditions []ReplayConditions
}

// ReplayTx is a transaction in the order of processing. Skipped ones aren't in
// the block, but processing made their stake reads.
type ReplayTx struct {
	Tx      *types.Transaction
	Skipped bool
}

// ReplayConditions are the block context and the stake reads of processing.
type ReplayConditions struct {
	Context vm.BlockContext
	// NewStakeReads returns the function that makes the stake reads before each
	// transaction of one replay.
	NewStakeReads func() func(sender common.Address, evm *vm.EVM)
}

// replayBlock runs all transactions of the block again. It returns the traces of
// those for which trace is set, by their position in the block, and only if the
// whole block had the same results as when it was processed. It stops when ctx
// ends: the RPC server gives each request one time limit (--rpc.timeout), and
// cancels it if the client leaves.
//
// Close to an upgrade there is more than one way the block could have been
// processed, and the block itself doesn't say which one. There, every one of
// them is run, even after one already matches: a candidate can match the
// receipts, the logs and the state root and still have run an inner call
// differently, for example when a contract passes BASEFEE to another one that
// doesn't log or return it. If more than one candidate matches and their traces
// differ, the request is ambiguous and returns an error instead of one of them
// at random. Everywhere else only one candidate exists, and this can't happen.
func (s *PublicTxTraceAPI) replayBlock(ctx context.Context, block *evmcore.EvmBlock, receipts types.Receipts, trace []bool) ([]*[]txtrace.ActionTrace, error) {
	replay, err := s.b.BlockReplay(block)
	if err != nil {
		return nil, fmt.Errorf("cannot replay block %v: %w", block.Number, err)
	}
	var mismatch error
	var matched [][]*[]txtrace.ActionTrace
	for _, conditions := range replay.Conditions {
		r := blockReplayer{
			api: s, block: block, replay: replay, context: conditions.Context, readStakes: conditions.NewStakeReads(),
			signer: gsignercache.Wrap(types.MakeSigner(s.b.ChainConfig(), block.Number)),
		}
		traces, err := r.run(ctx, receipts, trace)
		if err == nil {
			// a candidate's own run can finish an instant before the context
			// ends; check again here, before it's accepted, so a deadline that
			// fires right then still stops the request instead of going on to
			// compare candidates or save a trace past the time limit.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, fmt.Errorf("the replay of block %v exceeds the time limit for a request: %w", block.Number, ctxErr)
			}
			matched = append(matched, traces)
			continue
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("the replay of block %v exceeds the time limit for a request: %w", block.Number, err)
		}
		if !errors.Is(err, errReplayMismatch) {
			return nil, err
		}
		if mismatch == nil {
			mismatch = err
		}
	}
	if len(matched) == 0 {
		log.Error("Replay of a block has other results than the block", "block", block.Number, "err", mismatch)
		return nil, mismatch
	}
	if err := ctx.Err(); err != nil {
		// the comparison below can be as expensive as a replay itself when a
		// block has many candidates; don't run it past the request's own limit.
		return nil, fmt.Errorf("the replay of block %v exceeds the time limit for a request: %w", block.Number, err)
	}
	for _, other := range matched[1:] {
		if !sameTraces(matched[0], other) {
			err := fmt.Errorf("%w: block %v matches more than one way to run it, with different results", errReplayMismatch, block.Number)
			log.Error("Replay of a block matches more than one candidate with different results", "block", block.Number)
			return nil, err
		}
	}
	return matched[0], nil
}

// sameTraces returns whether two replays of the same block returned the same
// traces, comparing their full JSON the same way saved and replayed traces are
// compared elsewhere.
func sameTraces(a, b []*[]txtrace.ActionTrace) bool {
	aj, aerr := json.Marshal(a)
	bj, berr := json.Marshal(b)
	if aerr != nil || berr != nil {
		return false // can't prove they're the same
	}
	return bytes.Equal(aj, bj)
}

type blockReplayer struct {
	api        *PublicTxTraceAPI
	block      *evmcore.EvmBlock
	replay     *BlockReplay
	context    vm.BlockContext
	readStakes func(sender common.Address, evm *vm.EVM)
	signer     types.Signer
	state      *state.StateDB
}

func (r *blockReplayer) run(ctx context.Context, receipts types.Receipts, trace []bool) (_ []*[]txtrace.ActionTrace, err error) {
	parent := rpc.BlockNumber(r.block.Number.Int64() - 1)
	r.state, _, err = r.api.b.StateAndHeaderByNumberOrHash(ctx, rpc.BlockNumberOrHash{BlockNumber: &parent})
	if err != nil {
		return nil, fmt.Errorf("cannot get state for block %v, error: %w", r.block.Number, err)
	}
	traces := make([]*[]txtrace.ActionTrace, len(receipts))
	index := 0
	for i, tx := range r.replay.Txs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tx.Skipped {
			err = r.skipTx(ctx, tx.Tx, i)
		} else if index == len(receipts) {
			return nil, fmt.Errorf("%w: block %v has more transactions than receipts", errReplayMismatch, r.block.Number)
		} else {
			traces[index], err = r.runTx(ctx, tx.Tx, index, receipts[index], trace[index])
			index++
		}
		// the state treats a failed read as empty, so all results would be wrong
		if stateErr := r.state.Error(); stateErr != nil {
			err = stateErr
		}
		if err != nil {
			return nil, fmt.Errorf("cannot replay tx %s: %w", tx.Tx.Hash(), err)
		}
	}
	if index != len(receipts) {
		return nil, fmt.Errorf("%w: block %v has fewer transactions than receipts", errReplayMismatch, r.block.Number)
	}
	// computing the root over the whole state can itself take a while; a context
	// that already ended shouldn't still pay for it.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := r.state.IntermediateRoot(true)
	if err := r.state.Error(); err != nil {
		return nil, fmt.Errorf("cannot replay block %v: %w", r.block.Number, err)
	}
	if root != r.block.Root {
		return nil, fmt.Errorf("%w: replay of block %v has state root %s, the block has %s", errReplayMismatch, r.block.Number, root, r.block.Root)
	}
	return traces, nil
}

// apply runs a transaction with the given fee refund quota.
func (r *blockReplayer) apply(ctx context.Context, msg types.Message, tx *types.Transaction, index int, vmConfig vm.Config, quota *big.Int) (*evmcore.ExecutionResult, error) {
	config, txContext := r.api.b.ChainConfig(), evmcore.NewEVMTxContext(msg)
	r.state.Prepare(tx.Hash(), index)
	evm := vm.NewEVM(r.context, txContext, r.state, config, vmConfig)
	stop := context.AfterFunc(ctx, evm.Cancel)
	defer stop()
	r.readStakes(msg.From(), evm) // a trace starts after them, with the transaction
	result, err := evmcore.ApplyMessage(evm, msg, new(evmcore.GasPool).AddGas(msg.Gas()), quota)
	if evm.Cancelled() {
		return nil, ctx.Err()
	}
	return result, err
}

// skipTx repeats the effects of a transaction that block processing skipped.
func (r *blockReplayer) skipTx(ctx context.Context, tx *types.Transaction, index int) error {
	msg, err := evmcore.TxAsMessage(tx, r.signer, r.context.BaseFee)
	if err != nil {
		return err
	}
	if _, err := r.apply(ctx, msg, tx, index, r.replay.VMConfig, new(big.Int)); err == nil {
		return fmt.Errorf("%w: the block skipped it", errReplayMismatch)
	}
	return ctx.Err()
}

// runTx applies a transaction, compares the result with its receipt, and returns
// its traces if trace is set.
func (r *blockReplayer) runTx(ctx context.Context, tx *types.Transaction, index int, receipt *types.Receipt, trace bool) (*[]txtrace.ActionTrace, error) {
	msg, err := evmcore.TxAsMessage(tx, r.signer, r.context.BaseFee)
	if err != nil {
		return nil, err
	}
	isSfcTx := tx.To() != nil && *tx.To() == sfc.ContractAddress
	vmConfig := r.replay.VMConfig
	var tracer *txtrace.TraceStructLogger
	if trace && !isSfcTx {
		tracer = txtrace.NewTraceStructLogger(nil)
		tracer.SetTx(tx.Hash())
		tracer.SetFrom(msg.From())
		tracer.SetTo(msg.To())
		tracer.SetValue(*msg.Value())
		tracer.SetBlockHash(r.block.Hash)
		tracer.SetBlockNumber(r.block.Number)
		tracer.SetTxIndex(uint(index))
		vmConfig.Debug, vmConfig.Tracer = true, tracer
	}
	quota := receipt.FeeRefund // the replay refunds the same fee
	if quota == nil {
		quota = new(big.Int)
	}

	result, err := r.apply(ctx, msg, tx, index, vmConfig, quota)
	if result == nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: not executed, but it has a receipt: %v", errReplayMismatch, err)
	}
	r.state.Finalise(true)
	status := types.ReceiptStatusSuccessful
	if result.Failed() {
		status = types.ReceiptStatusFailed
	}
	switch {
	case status != receipt.Status:
		return nil, fmt.Errorf("%w: status %d, the receipt has %d", errReplayMismatch, status, receipt.Status)
	case result.UsedGas != receipt.GasUsed:
		return nil, fmt.Errorf("%w: %d gas used, the receipt has %d", errReplayMismatch, result.UsedGas, receipt.GasUsed)
	case result.FeeRefund.Cmp(quota) != 0:
		return nil, fmt.Errorf("%w: fee refund %s, the receipt has %s", errReplayMismatch, result.FeeRefund, quota)
	}
	if err := matchLogs(r.state.GetLogs(tx.Hash(), r.block.Hash), receipt.Logs); err != nil {
		return nil, err
	}

	if !trace {
		return nil, nil
	}
	if isSfcTx {
		from := msg.From()
		return &[]txtrace.ActionTrace{*txtrace.GetErrorTrace(r.block.Hash, *r.block.Number, &from, tx.To(), tx.Hash(), uint64(index), errors.New("sfc tx"))}, nil
	}
	tracer.SetGasUsed(result.UsedGas)
	tracer.SetFeeRefund(result.FeeRefund)
	tracer.ProcessTx()
	return tracer.FinishTrace(), nil
}

// matchLogs compares a replayed transaction's logs with its receipt's. A log
// isn't part of the state root, so a value a contract only logs, such as
// BASEFEE under a flat fee, doesn't show up in the state-root check at the
// end of the block either; matchLogs is what catches it instead, with only
// one candidate needed. A value a contract only returns, and never logs, is
// caught by neither: close to an upgrade, replayBlock's own comparison of
// every matching candidate's traces can still catch it, but only for a
// transaction this call asked for a trace of, and only if it reaches an
// inner call the candidates disagree on.
func matchLogs(got []*types.Log, want []*types.Log) error {
	if len(got) != len(want) {
		return fmt.Errorf("%w: %d logs, the receipt has %d", errReplayMismatch, len(got), len(want))
	}
	for i, g := range got {
		w := want[i]
		if g.Address != w.Address || len(g.Topics) != len(w.Topics) || !bytes.Equal(g.Data, w.Data) {
			return fmt.Errorf("%w: log %d differs from the receipt", errReplayMismatch, i)
		}
		for j, t := range g.Topics {
			if t != w.Topics[j] {
				return fmt.Errorf("%w: log %d differs from the receipt", errReplayMismatch, i)
			}
		}
	}
	return nil
}
