package eventcheck_test

import (
	"testing"

	"github.com/Fantom-foundation/go-opera/eventcheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/heavycheck"
)

func TestIsBan(t *testing.T) {
	for err, want := range map[error]bool{
		heavycheck.ErrWrongEventSig:    true,
		heavycheck.ErrMalformedTxSig:   true,
		heavycheck.ErrWrongPayloadHash: true,
		// The node may not have the data of an old epoch, so the peer did nothing wrong.
		heavycheck.ErrUnknownEpochEventLocator: false,
		eventcheck.ErrUnknownEpochBVs:          false,
		eventcheck.ErrUnknownEpochEV:           false,
	} {
		if got := eventcheck.IsBan(err); got != want {
			t.Errorf("IsBan(%v) = %v, want %v", err, got, want)
		}
	}
}
