package gossip

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestEmitUntilTimesOutIfBlockStaysBusy proves that EmitUntil's wait for the
// busy flag has its own time limit: a stuck flag must not be able to spin
// forever, hidden behind the package's own test timeout. It uses a bare
// testEnv with no genesis, engine or emitters, so nothing else can touch the
// busy flag and race with the forced value below.
func TestEmitUntilTimesOutIfBlockStaysBusy(t *testing.T) {
	env := &testEnv{Service: &Service{}}

	atomic.StoreUint32(&env.blockBusyFlag, 1)

	errCh := make(chan error, 1)
	go func() {
		errCh <- env.EmitUntil(func() bool { return false })
	}()

	select {
	case err := <-errCh:
		require.Error(t, err, "EmitUntil should return an error while the block stays busy")
	case <-time.After(35 * time.Second):
		t.Fatal("EmitUntil did not return within 35s while the block stayed busy")
	}
}
