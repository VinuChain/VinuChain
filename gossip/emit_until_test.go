package gossip

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestEmitUntilTimesOutIfBlockStaysBusy proves that EmitUntil's wait for the
// busy flag has its own time limit: a stuck flag must not be able to spin
// forever, hidden behind the package's own test timeout. It uses a bare
// testEnv with no genesis, engine or emitters, so nothing else can touch the
// busy flag and race with the forced value below. The busy-flag limit is set
// to a few milliseconds, so a passing run still ends in about 20ms; the
// test's own guard stays at 30s, the same as the production default, since a
// CI runner can pause for a second on its own and that must not fail this
// test. Only a removed or broken check takes anywhere near that long.
func TestEmitUntilTimesOutIfBlockStaysBusy(t *testing.T) {
	env := &testEnv{Service: &Service{}, blockBusyTimeout: 20 * time.Millisecond}

	atomic.StoreUint32(&env.blockBusyFlag, 1)

	errCh := make(chan error, 1)
	go func() {
		errCh <- env.EmitUntil(func() bool { return false })
	}()

	select {
	case err := <-errCh:
		require.Error(t, err, "EmitUntil should return an error while the block stays busy")
		require.True(t, strings.Contains(err.Error(), "stayed busy"), "unexpected error: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("EmitUntil did not return within 30s while the block stayed busy; the inner timeout check may have been removed")
	}
}
