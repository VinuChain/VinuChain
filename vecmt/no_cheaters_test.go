package vecmt

import (
	"fmt"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/dag"
	"github.com/Fantom-foundation/lachesis-base/inter/dag/tdag"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/inter/pos"
	"github.com/Fantom-foundation/lachesis-base/kvdb/memorydb"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
)

// makeTestEvent builds a tdag.TestEvent with the given fields and a unique ID.
// idSuffix is placed in the last byte so events with the same epoch/lamport remain distinct.
// If seq > 1, the first element of parents is used as the self-parent by SelfParent().
func makeTestEvent(creator idx.ValidatorID, seq idx.Event, lamport idx.Lamport, idSuffix uint8, parents ...hash.Event) *tdag.TestEvent {
	e := &tdag.TestEvent{}
	e.SetCreator(creator)
	e.SetSeq(seq)
	e.SetLamport(lamport)
	e.SetParents(hash.Events{})
	for _, p := range parents {
		e.AddParent(p)
	}
	var id [24]byte
	id[23] = idSuffix
	e.SetID(id)
	return e
}

// addToIndex wraps e with a CreationTime of inter.Timestamp(seq), stores it in events,
// adds it to vi, and flushes. Panics on Add error (consistent with other vecmt tests).
func addToIndex(t *testing.T, vi *Index, events map[hash.Event]dag.Event, e *tdag.TestEvent) {
	t.Helper()
	wrapped := &eventWithCreationTime{e, inter.Timestamp(e.Seq())}
	events[e.ID()] = wrapped
	if err := vi.Add(wrapped); err != nil {
		t.Fatalf("vi.Add: %v", err)
	}
	vi.Flush()
}

// TestNoCheaters_NilSelfParent verifies that a nil selfParent causes NoCheaters to return
// the options slice unchanged (fast path, no DAG traversal).
func TestNoCheaters_NilSelfParent(t *testing.T) {
	nodes := tdag.GenNodes(2)
	validators := pos.ArrayToValidators(nodes, []pos.Weight{1, 1})

	vi := NewIndex(func(err error) { panic(err) }, LiteConfig())
	vi.Reset(validators, memorydb.New(), nil)

	options := hash.Events{hash.ZeroEvent}
	result := vi.NoCheaters(nil, options)
	if len(result) != len(options) {
		t.Errorf("nil selfParent: got %d options, want %d", len(result), len(options))
	}
}

// TestNoCheaters_NoFork_ReturnsAll verifies that when no fork exists in the DAG,
// NoCheaters returns all candidate options unfiltered.
func TestNoCheaters_NoFork_ReturnsAll(t *testing.T) {
	nodes := tdag.GenNodes(2)
	nodeA, nodeB := nodes[0], nodes[1]
	validators := pos.ArrayToValidators(nodes, []pos.Weight{1, 1})

	events := make(map[hash.Event]dag.Event)
	getEvent := func(id hash.Event) dag.Event { return events[id] }

	vi := NewIndex(func(err error) { panic(err) }, LiteConfig())
	vi.Reset(validators, memorydb.New(), getEvent)

	a0 := makeTestEvent(nodeA, 1, 1, 0)
	b0 := makeTestEvent(nodeB, 1, 1, 1)
	// b1 is the self-parent; it references a0 as a cross-parent (no fork from A)
	b1 := makeTestEvent(nodeB, 2, 2, 2, b0.ID(), a0.ID())
	for _, e := range []*tdag.TestEvent{a0, b0, b1} {
		addToIndex(t, vi, events, e)
	}

	selfParent := b1.ID()
	options := hash.Events{a0.ID(), b0.ID()}
	result := vi.NoCheaters(&selfParent, options)
	if len(result) != 2 {
		t.Errorf("no-fork: got %d results, want 2", len(result))
	}
}

// TestNoCheaters_Fork checks that NoCheaters drops the events of a validator that made a
// fork, and of a creator that is not a validator. It keeps the events of an honest one.
//
// A creator that is not a validator must not be read as validator index 0. The weights
// decide the index, so the test runs with the honest validator at index 0 and at index 1.
func TestNoCheaters_Fork(t *testing.T) {
	for _, elemont := range []bool{false, true} {
		for honestIdx, honestWeight := range []pos.Weight{3, 1} {
			t.Run(fmt.Sprintf("elemont=%v/honestIdx=%d", elemont, honestIdx), func(t *testing.T) {
				nodes := tdag.GenNodes(3)
				honest, forker, outsider := nodes[0], nodes[1], nodes[2]
				validators := pos.ArrayToValidators(nodes[:2], []pos.Weight{honestWeight, 2})

				events := make(map[hash.Event]dag.Event)
				getEvent := func(id hash.Event) dag.Event { return events[id] }

				vi := NewIndex(func(err error) { panic(err) }, LiteConfig())
				vi.Reset(validators, memorydb.New(), getEvent)
				vi.SetElemont(elemont)

				h0 := makeTestEvent(honest, 1, 1, 0)
				f0 := makeTestEvent(forker, 1, 1, 1)
				// The second event with seq 1 is the fork, and h1 sees both.
				f0fork := makeTestEvent(forker, 1, 1, 2)
				h1 := makeTestEvent(honest, 2, 3, 3, h0.ID(), f0.ID(), f0fork.ID())
				for _, e := range []*tdag.TestEvent{h0, f0, f0fork, h1} {
					addToIndex(t, vi, events, e)
				}
				require.True(t, vi.AtLeastOneFork())

				// The index rejects events of the outsider, so only getEvent knows this one.
				o0 := makeTestEvent(outsider, 1, 1, 99)
				events[o0.ID()] = &eventWithCreationTime{o0, inter.Timestamp(1)}

				selfParent := h1.ID()
				options := hash.Events{h0.ID(), f0.ID(), f0fork.ID(), o0.ID()}
				require.Equal(t, hash.Events{h0.ID()}, vi.NoCheaters(&selfParent, options))
			})
		}
	}
}
