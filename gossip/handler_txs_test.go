package gossip

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/stretchr/testify/require"
)

// batchesPool records the batches that are added, and waits before it adds one.
type batchesPool struct {
	TxPool
	mu      sync.Mutex
	batches []types.Transactions
	resume  chan struct{}
}

func (pool *batchesPool) AddRemotes(txs []*types.Transaction) []error {
	pool.mu.Lock()
	pool.batches = append(pool.batches, txs)
	pool.mu.Unlock()
	<-pool.resume
	return make([]error, len(txs))
}

func (pool *batchesPool) OnlyNotExisting(hashes []common.Hash) []common.Hash {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	added := make(map[common.Hash]bool)
	for _, batch := range pool.batches {
		for _, tx := range batch {
			added[tx.Hash()] = true
		}
	}
	var res []common.Hash
	for _, hash := range hashes {
		if !added[hash] {
			res = append(res, hash)
		}
	}
	return res
}

func newTxsTestHandler(t *testing.T) (*handler, *batchesPool, *peer) {
	pool := &batchesPool{resume: make(chan struct{})}
	h := &handler{
		config:                DefaultConfig(cachescale.Identity),
		txpool:                pool,
		setCodeQueue:          newSetCodeQueue(),
		quitProgressBroadcast: make(chan struct{}),
	}
	h.txFetcher = h.makeTxFetcher()
	h.txFetcher.Start()
	h.loopsWg.Add(1)
	go h.setCodeLoop()
	p := newPeer(ProtocolVersion, p2p.NewPeer(randFuzzID(), "sender", nil), &fuzzRW{}, DefaultPeerCacheConfig(cachescale.Identity))
	t.Cleanup(func() {
		close(h.quitProgressBroadcast)
		close(pool.resume)
		h.loopsWg.Wait()
		h.txFetcher.Stop()
		p.Close()
	})
	return h, pool, p
}

// receive waits for a value until the deadline of the test.
func receive[T any](t *testing.T, values <-chan T, deadline <-chan time.Time) (value T) {
	t.Helper()
	select {
	case value = <-values:
	case <-deadline:
		t.Fatal("timeout")
	}
	return value
}

func (pool *batchesPool) resumeOne(t *testing.T, deadline <-chan time.Time) {
	t.Helper()
	select {
	case pool.resume <- struct{}{}:
	case <-deadline:
		t.Fatal("timeout: no batch is waiting")
	}
}

func setCodeTx(nonce uint64, authorizations int) *types.Transaction {
	return types.NewTx(&types.SetCodeTx{Nonce: nonce, AuthList: make([]types.SetCodeAuthorization, authorizations)})
}

// A v2.0.49 peer can send any number of authorizations in a message. All
// transactions must get to the pool in small batches, without fetching one of
// them again, even if they are announced while they wait.
func TestHandleTxs_QueuesAuthorizations(t *testing.T) {
	h, pool, p := newTxsTestHandler(t)
	deadline := time.After(20 * time.Second)
	txs := types.Transactions{
		setCodeTx(0, 600), setCodeTx(1, 600), types.NewTx(&types.LegacyTx{Nonce: 2}), setCodeTx(3, 1),
		setCodeTx(4, 400), setCodeTx(5, 1500), setCodeTx(6, 1000), setCodeTx(7, 1),
		setCodeTx(8, 0), // invalid, but costs the pool a sender
	}
	handled := make(chan struct{})
	go func() {
		defer close(handled)
		h.handleTxs(p, txs)
	}()
	require.Eventually(t, func() bool { // handleTxs and setCodeLoop wait for the pool
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return len(pool.batches) == 2
	}, 10*time.Second, time.Millisecond)

	unknown := setCodeTx(9, 1)
	requests := make(chan []interface{}, 100)
	announce(t, h, append(slices.Clone(txs), unknown), requests)
	onlyUnknown := []interface{}{unknown.Hash()}
	require.Equal(t, onlyUnknown, receive(t, requests, deadline))
	for i := 0; i < 6; i++ {
		pool.resumeOne(t, deadline)
	}
	receive(t, handled, deadline)
	require.ElementsMatch(t, []types.Transactions{
		{txs[0], txs[2], txs[8]}, {txs[1], txs[3]}, {txs[4]}, {txs[5]}, {txs[6]}, {txs[7]},
	}, pool.batches)
	for len(requests) > 0 { // it is requested again until it arrives
		require.Equal(t, onlyUnknown, <-requests)
	}
}

// Without room in the queue, a transaction must be fetched from its other
// announcers. Otherwise a peer could delay it with a message that is too large.
func TestHandleTxs_FetchesAgainIfQueueFull(t *testing.T) {
	h, pool, p := newTxsTestHandler(t)
	deadline := time.After(20 * time.Second)
	h.setCodeQueue.size = setCodeQueueSize
	txs := types.Transactions{setCodeTx(0, 1000), setCodeTx(1, 1)}
	requests := make(chan []interface{}, 100)
	announce(t, h, txs, requests)
	require.Len(t, receive(t, requests, deadline), 2)

	go h.handleTxs(p, txs)
	pool.resumeOne(t, deadline)
	for {
		if ids := receive(t, requests, deadline); len(ids) == 1 { // a request before the fetcher knew has both
			require.Equal(t, txs[1].Hash(), ids[0])
			return
		}
	}
}

func announce(t *testing.T, h *handler, txs types.Transactions, requests chan []interface{}) {
	var ids []interface{}
	for _, tx := range txs {
		ids = append(ids, tx.Hash())
	}
	require.NoError(t, h.txFetcher.NotifyAnnounces("other", ids, time.Now(), func(ids []interface{}) error {
		requests <- ids
		return nil
	}))
}

func TestSetCodeQueue_Limits(t *testing.T) {
	large := func(size int) types.Transactions {
		return types.Transactions{types.NewTx(&types.SetCodeTx{Data: make([]byte, size)})}
	}
	q := newSetCodeQueue()
	require.Empty(t, q.add("a", large(setCodeQueueSize/4)))
	require.Len(t, q.add("a", large(setCodeQueueSize/2-1000)), 1, "more than half of the queue")
	require.Empty(t, newSetCodeQueue().add("a", large(setCodeQueueSize/2-1000)), "the largest message must fit")

	q = newSetCodeQueue()
	var nonce uint64
	batch := func(size int) (txs types.Transactions) {
		for ; size > 0; nonce++ {
			txs = append(txs, setCodeTx(nonce, maxAuthorizationsAtOnce))
			size -= int(txs[len(txs)-1].Size())
		}
		return txs
	}
	first, second := batch(setCodeQueueSize), batch(setCodeQueueSize)
	room := setCodeQueueSize
	for _, sent := range []struct {
		peer string
		txs  types.Transactions
	}{{"a", first}, {"b", second}, {"c", batch(setCodeQueueSize)}} {
		require.NotEmpty(t, q.add(sent.peer, sent.txs))
		require.LessOrEqual(t, q.peerSizes[sent.peer], room/2, "a peer must leave room for others")
		require.Greater(t, q.peerSizes[sent.peer], room/2-int(first[0].Size()))
		room = setCodeQueueSize - q.size
	}
	require.Empty(t, q.add("d", first[:1]), "it is already in the queue")

	for i := range 2 {
		require.Equal(t, first[i:i+1], q.next(), "peers must take turns")
		require.Equal(t, second[i:i+1], q.next(), "peers must take turns")
		if i == 0 {
			q.done(q.next()) // of peer c
		}
	}
	q.done(slices.Concat(first[:2], second[:2]))
	taken := make(map[common.Hash]bool)
	for txs := q.next(); len(txs) > 0; txs = q.next() {
		require.Len(t, txs, 1)
		require.False(t, taken[txs[0].Hash()])
		taken[txs[0].Hash()] = true
		require.Empty(t, q.onlyNotQueued([]common.Hash{txs[0].Hash()}))
		q.done(txs)
	}
	require.Zero(t, q.size)
	require.Empty(t, q.txs)
	require.Empty(t, q.peerSizes)
	require.Empty(t, q.hashes)
}
