package emitter

import (
	"math"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/emitter/ancestor"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/utils/piecefunc"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter"
)

// TestIsAllowedToEmit_IdleGate_OptimisticPreCheck checks that an idle validator
// that emitted a moment ago may emit an event with txs, but not an empty one.
func TestIsAllowedToEmit_IdleGate_OptimisticPreCheck(t *testing.T) {
	em, external, _ := newTestEmitter(t)

	// isAllowedToEmit queries the world for the latest block index to
	// compute passedBlocks. Return 0 so passedBlocks == 0 and no
	// block-slack-based force-emit fires.
	external.EXPECT().GetLatestBlockIndex().Return(idx.Block(0)).AnyTimes()

	// Set emitter state so we land squarely inside the idle-gate check:
	//   - previous emission 200ms ago: passedTime ~ 200ms, which is
	//     >= intervals.Min (110ms) and << intervals.Max (~55s after
	//     RandomizeEmitTime). That skips both the Min-interval gate and
	//     the Max-interval force-emit.
	//   - originatedTxs empty (default after NewEmitter) so idle() is true.
	//   - stakeRatio for our validator set to 0 so the "top validator"
	//     branch collapses passedTimeIdle onto passedTime.
	now := time.Now()
	em.prevEmittedAtTime = now.Add(-200 * time.Millisecond)
	em.prevIdleTime = now.Add(-200 * time.Millisecond)
	em.prevEmittedAtBlock = 0
	em.stakeRatio = map[idx.ValidatorID]uint64{em.config.Validator.ID: 0}

	// Build a minimal mutable event owned by our validator with plenty of
	// gas power so the low-power branches are skipped.
	e := &inter.MutableEventPayload{}
	e.SetCreator(em.config.Validator.ID)
	e.SetGasPowerLeft(inter.GasPowerLeft{
		Gas: [inter.GasPowerConfigs]uint64{math.MaxUint64, math.MaxUint64},
	})

	// metric = 1.0 (full DecimalUnit) so adjustedPassedTime tracks
	// passedTime and no efficiency-metric branch trips.
	metric := ancestor.Metric(piecefunc.DecimalUnit)

	require.True(t, em.idle(),
		"precondition: emitter must be idle (empty originatedTxs buffer)")

	require.True(t, em.isAllowedToEmit(e, true, metric, nil),
		"an idle validator must be allowed to emit an event with txs")
	require.False(t, em.isAllowedToEmit(e, false, metric, nil),
		"an idle validator must not emit an empty event before the maximum interval")
}

// TestCreateEvent_PreCheckUsesOptimisticETxs pins that createEvent calls
// isAllowedToEmit with eTxs=true before it adds txs. It reads the source code,
// because the tests in this package stop createEvent in Build, before that call.
func TestCreateEvent_PreCheckUsesOptimisticETxs(t *testing.T) {
	src, err := os.ReadFile("emitter.go")
	require.NoError(t, err, "must be able to read emitter.go from package dir")

	// Match the first isAllowedToEmit(...) call in createEvent — the
	// pre-check on the line following the "Pre-check if event should be
	// emitted" comment block. We assert it passes eTxs=true.
	preCheck := regexp.MustCompile(
		`Pre-check if event should be emitted[^\n]*\n(?:[^\n]*\n){1,10}?\s*if !em\.isAllowedToEmit\(mutEvent,\s*(true|false),`)
	match := preCheck.FindSubmatch(src)
	require.NotNil(t, match, "could not locate the createEvent pre-check in emitter.go")
	require.Equal(t, "true", string(match[1]),
		"the pre-check must pass eTxs=true, or an idle validator holds back "+
			"its pending txs until the maximum emit interval")
}
