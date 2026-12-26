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
// to a few milliseconds, so the test runs fast; the test's own guard is a
// second, far shorter than the limit the production code defaults to, so a
// removed check still fails the test quickly instead of hanging for the
// package's real test timeout.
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
	case <-time.After(time.Second):
		t.Fatal("EmitUntil did not return within 1s while the block stayed busy; the inner timeout check may have been removed")
	}
}
