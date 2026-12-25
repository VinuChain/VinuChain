package gossip

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPeerRateLimiter_AllowCountsEachCall(t *testing.T) {
	r := newPeerRateLimiter()

	for i := 0; i < peerRateLimitMaxMsgs; i++ {
		require.True(t, r.Allow("peer1"), "expected Allow to return true for message %d", i+1)
	}
	require.False(t, r.Allow("peer1"), "expected Allow to return false after exceeding rate limit")
}

func TestPeerRateLimiter_WindowReset(t *testing.T) {
	r := newPeerRateLimiter()

	for i := 0; i < peerRateLimitMaxMsgs; i++ {
		r.Allow("peer1")
	}
	require.False(t, r.Allow("peer1"))

	// Move the start of the window back, as if the window has ended.
	r.mu.Lock()
	r.buckets["peer1"].windowStart = r.buckets["peer1"].windowStart.Add(-peerRateLimitWindow)
	r.mu.Unlock()

	require.True(t, r.Allow("peer1"), "expected Allow to return true after window reset")
}

func TestPeerEventQuota_AcquireRelease(t *testing.T) {
	q := newPeerEventQuota()

	ok := q.Acquire("peer1", defaultMaxEventsPerPeer)
	require.True(t, ok)

	ok = q.Acquire("peer1", 1)
	require.False(t, ok)

	// Another peer has its own quota.
	ok = q.Acquire("peer2", defaultMaxEventsPerPeer)
	require.True(t, ok)

	q.Release("peer1", defaultMaxEventsPerPeer)
	ok = q.Acquire("peer1", 1)
	require.True(t, ok)
	q.Release("peer1", 1)
	q.Release("peer2", defaultMaxEventsPerPeer)
}

func TestPeerStreamQuota_AcquireRelease(t *testing.T) {
	q := newPeerStreamQuota()

	ok := q.Acquire("peer1", defaultMaxStreamsPerPeer)
	require.True(t, ok)

	ok = q.Acquire("peer1", 1)
	require.False(t, ok)

	// A full release also deletes the peer's entry.
	q.Release("peer1", defaultMaxStreamsPerPeer)
	q.mu.Lock()
	_, exists := q.pending["peer1"]
	q.mu.Unlock()
	require.False(t, exists)
}

func TestPeerEventQuota_RemovePeer(t *testing.T) {
	q := newPeerEventQuota()
	q.Acquire("peer1", 5)
	q.RemovePeer("peer1")

	ok := q.Acquire("peer1", defaultMaxEventsPerPeer)
	require.True(t, ok)
	q.Release("peer1", defaultMaxEventsPerPeer)
}

func TestPeerStreamQuota_BlocksWhenFull(t *testing.T) {
	q := newPeerStreamQuota()
	const peer = "peer1"
	const n = defaultMaxStreamsPerPeer / 2

	ok := q.Acquire(peer, n)
	require.True(t, ok)

	ok = q.Acquire(peer, n)
	require.True(t, ok)

	ok = q.Acquire(peer, 1)
	require.False(t, ok)

	q.Release(peer, n)
	q.Release(peer, n)

	ok = q.Acquire(peer, defaultMaxStreamsPerPeer)
	require.True(t, ok)
	q.Release(peer, defaultMaxStreamsPerPeer)
}

// TestPeerEventQuota_FitsFullDagChunk verifies that the per-peer DAG event
// quota is large enough to accept one full sync chunk (DefaultChunkItemsNum
// from dagstreamleecher) without rejection. With ParallelChunksDownload up
// to 6, a single sync session legitimately delivers up to 6×500 = 3000
// in-flight events from one peer; a quota smaller than that drops every
// chunk and spams "peer exceeded event processing quota" during normal
// catch-up.
func TestPeerEventQuota_FitsFullDagChunk(t *testing.T) {
	q := newPeerEventQuota()
	const oneChunk = 500 // dagstreamleecher.DefaultConfig().Session.DefaultChunkItemsNum
	const parallelChunks = 6
	require.True(t, q.Acquire("peer1", oneChunk),
		"quota must accept a single full DAG chunk")
	for i := 1; i < parallelChunks; i++ {
		require.True(t, q.Acquire("peer1", oneChunk),
			"quota must accept up to ParallelChunksDownload in-flight chunks")
	}
}

// TestPeerStreamQuota_FitsFullStreamChunk verifies the BV/BR/EP per-peer
// stream quota accepts one full chunk (DefaultChunkItemsNum) without
// rejection. Same reasoning as the DAG event variant — BV/BR/EP chunks
// are sized identically by their leechers.
func TestPeerStreamQuota_FitsFullStreamChunk(t *testing.T) {
	q := newPeerStreamQuota()
	const oneChunk = 500
	require.True(t, q.Acquire("peer1", oneChunk),
		"stream quota must accept a single full BV/BR/EP chunk")
}

func TestPeerEventQuota_ConcurrentSafety(t *testing.T) {
	q := newPeerEventQuota()
	const goroutines = 50
	const batchSize = 1

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if q.Acquire("peer", batchSize) {
				q.Release("peer", batchSize)
			}
		}()
	}
	wg.Wait()

	q.mu.Lock()
	pending := q.pending["peer"]
	q.mu.Unlock()
	require.GreaterOrEqual(t, pending, 0)
}
