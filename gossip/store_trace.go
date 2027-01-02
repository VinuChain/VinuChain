package gossip

import (
	"errors"
	"fmt"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/utils/rlpstore"
)

// TraceBlockHeight reads the latest block for the offline trace commands.
// The node's getters terminate the process on store errors. A command must
// instead return the error and close any databases it has opened.
func (s *Store) TraceBlockHeight() (idx.Block, error) {
	var state *BlockEpochState
	if cached := s.cache.BlockEpochState.Load(); cached != nil {
		state = cached.(*BlockEpochState)
	} else {
		var err error
		state, err = rlpstore.Read[BlockEpochState](s.table.BlockEpochState, []byte(sKey))
		if err != nil {
			return 0, fmt.Errorf("read latest block: %w", err)
		}
	}
	if state == nil || state.BlockState == nil {
		return 0, errors.New("latest block state is missing")
	}
	return state.BlockState.LastBlock.Idx, nil
}

// TraceBlockTransactions follows GetBlockTxs order and filtering. An absent
// block is a gap in the range. An absent record referenced by a stored block
// is an error, so a partial deletion can report exactly where it stopped.
func (s *Store) TraceBlockTransactions(n idx.Block) (txs types.Transactions, found bool, err error) {
	if n == 0 {
		// GetBlock(0) represents the synthetic genesis with no transactions.
		return nil, true, nil
	}
	block, err := rlpstore.Read[inter.Block](s.table.Blocks, n.Bytes())
	if err != nil || block == nil {
		return nil, false, err
	}
	for _, ids := range [][]common.Hash{block.InternalTxs, block.Txs} {
		for _, id := range ids {
			tx, err := s.evm.ReadTx(id)
			if err != nil {
				return nil, true, fmt.Errorf("read transaction %s: %w", id, err)
			}
			if tx == nil {
				return nil, true, fmt.Errorf("transaction %s not found", id)
			}
			if actual := tx.Hash(); actual != id {
				return nil, true, fmt.Errorf("transaction hash %s differs from key %s", actual, id)
			}
			txs = append(txs, tx)
		}
	}
	for _, id := range block.Events {
		event, err := rlpstore.Read[inter.EventPayload](s.table.Events, id.Bytes())
		if err != nil {
			return nil, true, fmt.Errorf("read event %s: %w", id, err)
		}
		if event == nil {
			return nil, true, fmt.Errorf("event %s not found", id)
		}
		if event.ID() != id {
			return nil, true, fmt.Errorf("event ID %s differs from key %s", event.ID(), id)
		}
		// The event ID commits to the declared payload hash. Check the
		// decoded payload as well before selecting traces by transaction.
		if event.PayloadHash() != inter.CalcPayloadHash(event) {
			return nil, true, fmt.Errorf("event %s has an inconsistent payload hash", id)
		}
		if (id == fixTxEvent1 && len(event.Txs()) <= fixTxEventPos1) ||
			(id == fixTxEvent2 && len(event.Txs()) <= fixTxEventPos2) {
			return nil, true, fmt.Errorf("event %s lacks the transaction for its historical correction", id)
		}
		fixEventTxHashes(event)
		txs = append(txs, event.Txs()...)
	}
	for i, index := range block.SkippedTxs {
		if uint64(index) >= uint64(len(txs)) || (i > 0 && index <= block.SkippedTxs[i-1]) {
			return nil, true, fmt.Errorf("invalid skipped transaction index %d at position %d", index, i)
		}
	}
	return inter.FilterSkippedTxs(txs, block.SkippedTxs), true, nil
}
