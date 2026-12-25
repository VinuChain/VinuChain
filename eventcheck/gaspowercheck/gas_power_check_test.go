package gaspowercheck

import (
	"math"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/inter/pos"

	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
)

// mockEvent is a minimal implementation of inter.EventI for testing calcGasPower.
type mockEvent struct {
	epoch        idx.Epoch
	creator      idx.ValidatorID
	selfParent   *hash.Event
	medianTime   inter.Timestamp
	gasPowerLeft inter.GasPowerLeft
	gasPowerUsed uint64
}

// dag.Event interface
func (e *mockEvent) Epoch() idx.Epoch                 { return e.epoch }
func (e *mockEvent) Creator() idx.ValidatorID         { return e.creator }
func (e *mockEvent) SelfParent() *hash.Event          { return e.selfParent }
func (e *mockEvent) MedianTime() inter.Timestamp      { return e.medianTime }
func (e *mockEvent) GasPowerLeft() inter.GasPowerLeft { return e.gasPowerLeft }
func (e *mockEvent) GasPowerUsed() uint64             { return e.gasPowerUsed }
func (e *mockEvent) Seq() idx.Event                   { return 1 }
func (e *mockEvent) Frame() idx.Frame                 { return 0 }
func (e *mockEvent) Lamport() idx.Lamport             { return 0 }
func (e *mockEvent) Parents() hash.Events             { return nil }
func (e *mockEvent) IsSelfParent(hash.Event) bool     { return false }
func (e *mockEvent) ID() hash.Event                   { return hash.Event{} }
func (e *mockEvent) String() string                   { return "mockEvent" }
func (e *mockEvent) Size() int                        { return 0 }

// inter.EventI additional interface
func (e *mockEvent) Version() uint8                { return 1 }
func (e *mockEvent) NetForkID() uint16             { return 0 }
func (e *mockEvent) CreationTime() inter.Timestamp { return e.medianTime }
func (e *mockEvent) PrevEpochHash() *hash.Hash     { return nil }
func (e *mockEvent) Extra() []byte                 { return nil }
func (e *mockEvent) HashToSign() hash.Hash         { return hash.Hash{} }
func (e *mockEvent) Locator() inter.EventLocator   { return inter.EventLocator{} }
func (e *mockEvent) AnyTxs() bool                  { return false }
func (e *mockEvent) AnyBlockVotes() bool           { return false }
func (e *mockEvent) AnyEpochVote() bool            { return false }
func (e *mockEvent) AnyMisbehaviourProofs() bool   { return false }
func (e *mockEvent) PayloadHash() hash.Hash        { return hash.Hash{} }

// TestCalcGasPower_GasRefundSaturation checks that a saturated GasRefund gives the
// maximum gas power. Two additions could wrap around instead, and peers would then
// reject the validator's events: GasRefund plus the gas left from the last epoch, and
// that sum plus the gas for the elapsed time.
func TestCalcGasPower_GasRefundSaturation(t *testing.T) {
	const (
		validatorID idx.ValidatorID = 1
		epoch       idx.Epoch       = 2
		prevTime    inter.Timestamp = 1_000_000
		maxGasPower uint64          = 3_600_000_000 // AllocPerSec * MaxAllocPeriod
	)

	builder := pos.NewBuilder()
	builder.Set(validatorID, 1_000_000)

	prevEvent := iblockproc.EventInfo{
		ID:           hash.Event{1}, // not the zero event, so that its gas counts
		GasPowerLeft: inter.GasPowerLeft{Gas: [inter.GasPowerConfigs]uint64{1, 1}},
		Time:         prevTime,
	}
	cfg := Config{
		AllocPerSec:     1_000_000,
		MaxAllocPeriod:  inter.Timestamp(time.Hour),
		MinEnsuredAlloc: 1_000_000,
		// No startup gas, because it could hide a wrapped value.
	}
	ctx := &ValidationContext{
		Epoch:           epoch,
		Configs:         [inter.GasPowerConfigs]Config{cfg, cfg},
		EpochStart:      prevTime,
		Validators:      builder.Build(),
		ValidatorStates: []ValidatorState{{PrevEpochEvent: prevEvent, GasRefund: math.MaxUint64}},
	}

	for _, elapsed := range []time.Duration{0, time.Second} {
		t.Run(elapsed.String(), func(t *testing.T) {
			event := &mockEvent{
				epoch:      epoch,
				creator:    validatorID,
				medianTime: prevTime + inter.Timestamp(elapsed),
			}
			if got := calcGasPower(event, nil, ctx, cfg); got != maxGasPower {
				t.Errorf("calcGasPower = %d, want %d", got, maxGasPower)
			}
		})
	}
}
