package dagstreamleecher

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"

	"github.com/Fantom-foundation/go-opera/gossip/protocols/dag/dagstream"
)

const testEpoch = idx.Epoch(5)

func TestSelectSessionPeerCandidates(t *testing.T) {
	const (
		minRestart = time.Hour
		maxRestart = 100 * time.Hour
	)
	// Session ages are far from the limits, so the time a test takes is irrelevant.
	const (
		justEnded  = time.Duration(0)
		afterMin   = 10 * time.Hour
		afterMax   = 1000 * time.Hour
		noPrevious = 0 // session.try of a leecher without sessions in this epoch
	)
	past := map[string]idx.Epoch{"past": testEpoch - 1}
	current := map[string]idx.Epoch{"past": testEpoch - 1, "current1": testEpoch, "current2": testEpoch}
	future := map[string]idx.Epoch{"past": testEpoch - 1, "future1": testEpoch + 1, "future2": testEpoch + 9}
	mixed := map[string]idx.Epoch{"past": testEpoch - 1, "current": testEpoch, "future": testEpoch + 1}

	for name, tt := range map[string]struct {
		peers        map[string]idx.Epoch
		try          uint32
		sinceEnd     time.Duration
		paused       bool
		forceSyncing bool
		expected     []string
	}{
		"paused":                                {peers: mixed, try: noPrevious, paused: true},
		"only past peers":                       {peers: past, try: noPrevious},
		"first session, current epoch":          {peers: current, try: noPrevious, expected: []string{"current1", "current2"}},
		"first session prefers future epochs":   {peers: mixed, try: noPrevious, expected: []string{"future"}},
		"restart prefers future epochs":         {peers: mixed, try: 3, sinceEnd: afterMin, expected: []string{"future"}},
		"every 5th try uses current epoch":      {peers: mixed, try: 4, sinceEnd: afterMin, expected: []string{"current"}},
		"5th try without current epoch peers":   {peers: future, try: 4, sinceEnd: afterMin, expected: []string{"future1", "future2"}},
		"restart too early":                     {peers: mixed, try: 1, sinceEnd: justEnded},
		"restart too early, even when forced":   {peers: mixed, try: 1, sinceEnd: justEnded, forceSyncing: true},
		"nothing to sync before max restart":    {peers: current, try: 1, sinceEnd: afterMin},
		"forced to sync before max restart":     {peers: current, try: 1, sinceEnd: afterMin, forceSyncing: true, expected: []string{"current1", "current2"}},
		"periodic sync after max restart delay": {peers: current, try: 1, sinceEnd: afterMax, expected: []string{"current1", "current2"}},
	} {
		t.Run(name, func(t *testing.T) {
			config := LiteConfig()
			config.MinSessionRestart = minRestart
			config.MaxSessionRestart = maxRestart
			// The leecher is not started, so nothing else touches its state.
			leecher := New(testEpoch, false, config, Callbacks{
				PeerEpoch: func(peer string) idx.Epoch { return tt.peers[peer] },
			})
			for peer := range tt.peers {
				require.NoError(t, leecher.RegisterPeer(peer))
			}
			leecher.session.try = tt.try
			leecher.session.endTime = time.Now().Add(-tt.sinceEnd)
			leecher.paused = tt.paused
			leecher.forceSyncing = tt.forceSyncing

			require.ElementsMatch(t, tt.expected, leecher.selectSessionPeerCandidates())
		})
	}
}

func TestNotifyChunkReceived(t *testing.T) {
	event := hash.Event{1}
	stale := time.Unix(1_000_000, 0)

	// start returns a leecher with one ongoing session. Events that the session
	// passes on for processing arrive on the returned channel.
	start := func(t *testing.T) (*Leecher, chan hash.Event) {
		processed := make(chan hash.Event, 1)
		leecher := New(testEpoch, false, LiteConfig(), Callbacks{
			IsProcessed: func(id hash.Event) bool {
				processed <- id
				return true
			},
			RequestChunk: func(string, dagstream.Request) error { return nil },
			Suspend:      func(string) bool { return true },
			PeerEpoch:    func(string) idx.Epoch { return testEpoch },
		})
		leecher.startSession([]string{"peer"})
		leecher.session.lastReceived = stale
		t.Cleanup(leecher.Stop)
		return leecher, processed
	}

	t.Run("no session", func(t *testing.T) {
		leecher, _ := start(t)
		id := getSessionID(testEpoch, 0)
		leecher.terminateSession()
		require.NoError(t, leecher.NotifyChunkReceived(id, event, false))
		require.Equal(t, stale, leecher.session.lastReceived)
	})

	t.Run("other session", func(t *testing.T) {
		leecher, _ := start(t)
		require.NoError(t, leecher.NotifyChunkReceived(getSessionID(testEpoch, 7), event, true))
		require.Equal(t, stale, leecher.session.lastReceived)
		require.NotNil(t, leecher.session.agent, "another session's chunk must not end this one")
		require.EqualValues(t, 1, leecher.session.try)
	})

	t.Run("chunk is passed to the session", func(t *testing.T) {
		leecher, processed := start(t)
		require.NoError(t, leecher.NotifyChunkReceived(getSessionID(testEpoch, 0), event, false))
		select {
		case id := <-processed:
			require.Equal(t, event, id)
		case <-time.After(10 * time.Second):
			t.Fatal("chunk did not reach the session")
		}
		require.True(t, leecher.session.lastReceived.After(stale))
		require.NotNil(t, leecher.session.agent)
	})

	t.Run("last chunk ends the session", func(t *testing.T) {
		leecher, _ := start(t)
		agent := leecher.session.agent
		require.NoError(t, leecher.NotifyChunkReceived(getSessionID(testEpoch, 0), event, true))
		require.True(t, leecher.session.lastReceived.After(stale))
		require.Nil(t, leecher.session.agent)
		require.True(t, agent.Stopped())
		require.EqualValues(t, 1, leecher.session.try, "a session with data is not penalized")
	})

	t.Run("empty session is penalized", func(t *testing.T) {
		leecher, _ := start(t)
		require.NoError(t, leecher.NotifyChunkReceived(getSessionID(testEpoch, 0), hash.Event{}, true))
		require.Nil(t, leecher.session.agent)
		require.EqualValues(t, 2, leecher.session.try)
	})
}
