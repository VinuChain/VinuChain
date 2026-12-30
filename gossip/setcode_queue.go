package gossip

import (
	"slices"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

const (
	// maxAuthorizationsAtOnce limits how many authorizations are recovered for
	// a message before the next message of the peer is handled. Recovering one
	// costs as much as recovering the sender of a transaction, and a message can
	// have this many transactions.
	maxAuthorizationsAtOnce = hardLimitItems

	// setCodeQueueSize limits the size of the transactions in setCodeQueue. One
	// peer can take half of it, which is enough for the largest message.
	setCodeQueueSize = 2 * protocolMaxMsgSize
)

// setCodeQueue holds the set-code transactions of messages that have too many
// authorizations to recover at once. One goroutine adds them to the pool, so
// that they take the time of one CPU core at most.
type setCodeQueue struct {
	mu        sync.Mutex
	peers     []string                      // with queued transactions, in the order of their turns
	txs       map[string]types.Transactions // by the peer that sent them
	peerSizes map[string]int
	size      int
	hashes    map[common.Hash]struct{} // includes those that are being added to the pool
	wake      chan struct{}
}

func newSetCodeQueue() *setCodeQueue {
	return &setCodeQueue{
		txs:       make(map[string]types.Transactions),
		peerSizes: make(map[string]int),
		hashes:    make(map[common.Hash]struct{}),
		wake:      make(chan struct{}, 1),
	}
}

// leadingTxsAtOnce returns how many of the first transactions can be processed
// at once. No transaction is too large on its own.
func leadingTxsAtOnce(txs types.Transactions) int {
	authorizations := 0
	for i, tx := range txs {
		count := len(tx.SetCodeAuthorizations())
		if count > 0 && authorizations > 0 && authorizations+count > maxAuthorizationsAtOnce {
			return i
		}
		authorizations += count
	}
	return len(txs)
}

// add returns the transactions that there is no room for.
func (q *setCodeQueue) add(peer string, txs types.Transactions) (rejected types.Transactions) {
	if len(txs) == 0 {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()

	for _, tx := range txs {
		if _, ok := q.hashes[tx.Hash()]; ok {
			continue
		}
		size := int(tx.Size())
		if q.peerSizes[peer]+size > setCodeQueueSize-q.size-size { // leaves room for other peers
			rejected = append(rejected, tx)
			continue
		}
		if len(q.txs[peer]) == 0 {
			q.peers = append(q.peers, peer)
		}
		q.txs[peer] = append(q.txs[peer], tx)
		q.peerSizes[peer] += size
		q.size += size
		q.hashes[tx.Hash()] = struct{}{}
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return rejected
}

// next takes transactions of one peer that can be processed at once. The peers
// take turns. The caller must call done after that.
func (q *setCodeQueue) next() types.Transactions {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.peers) == 0 {
		return nil
	}
	peer := q.peers[0]
	q.peers = slices.Delete(q.peers, 0, 1)
	txs := q.txs[peer]
	n := leadingTxsAtOnce(txs)
	batch := slices.Clone(txs[:n])
	clear(txs[:n]) // the array stays in use, but must not keep them in memory
	for _, tx := range batch {
		q.peerSizes[peer] -= int(tx.Size())
		q.size -= int(tx.Size())
	}
	if n == len(txs) {
		delete(q.txs, peer)
		delete(q.peerSizes, peer)
	} else {
		q.txs[peer] = txs[n:]
		q.peers = append(q.peers, peer)
	}
	return batch
}

func (q *setCodeQueue) done(txs types.Transactions) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for _, tx := range txs {
		delete(q.hashes, tx.Hash())
	}
}

// onlyNotQueued returns the hashes of transactions that are not in the queue.
func (q *setCodeQueue) onlyNotQueued(hashes []common.Hash) []common.Hash {
	q.mu.Lock()
	defer q.mu.Unlock()

	res := make([]common.Hash, 0, len(hashes))
	for _, hash := range hashes {
		if _, ok := q.hashes[hash]; !ok {
			res = append(res, hash)
		}
	}
	return res
}

// setCodeLoop adds the queued transactions to the pool.
func (h *handler) setCodeLoop() {
	defer h.loopsWg.Done()
	for {
		select {
		case <-h.setCodeQueue.wake:
		case <-h.quitProgressBroadcast:
			return
		}
		for txs := h.setCodeQueue.next(); len(txs) > 0; txs = h.setCodeQueue.next() {
			h.txpool.AddRemotes(txs)
			h.setCodeQueue.done(txs)
			select {
			case <-h.quitProgressBroadcast:
				return
			default:
			}
		}
	}
}
