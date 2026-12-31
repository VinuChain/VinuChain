package gossip

import (
	"testing"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/stretchr/testify/require"
)

// TestGetEpochStoreNilGuard verifies that getEpochStore returns nil without
// panicking when the epoch store has not yet been initialized.
func TestGetEpochStoreNilGuard(t *testing.T) {
	var s Store
	es := s.getEpochStore(idx.Epoch(1))
	require.Nil(t, es)
}
