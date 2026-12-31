package gossip

import (
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/dag"
	"github.com/stretchr/testify/require"
)

// TestDagIndexerReportsMissingEvent verifies that the DAG index gets a plain
// nil for an event that is not in the store. A nil *inter.Event inside a
// dag.Event would pass its nil check and panic.
func TestDagIndexerReportsMissingEvent(t *testing.T) {
	env := newTestEnv(2, 3)
	defer env.Close()

	missing := hash.FakeEvent()
	head := new(dag.MutableBaseEvent)
	head.SetParents(hash.Events{missing})
	requireMissing := func() {
		t.Helper()
		err := env.dagIndexer.DfsSubgraph(head, func(hash.Event) bool { return true })
		require.EqualError(t, err, "event not found "+missing.String())
	}

	// The event source set by newService.
	requireMissing()

	// The event source set when the epoch changes.
	epoch := env.store.GetEpoch()
	env.t = env.t.Add(nextEpoch)
	require.NoError(t, env.EmitUntil(func() bool { return env.store.GetEpoch() > epoch }))
	requireMissing()
}
