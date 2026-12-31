package gossip

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/utils/workers"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/log"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/inter/iblockproc"
)

type panickingTransactor struct{ busy *uint32 }

func (p panickingTransactor) PopInternalTxs(iblockproc.BlockCtx, iblockproc.BlockState, iblockproc.EpochState, bool, *state.StateDB) types.Transactions {
	if atomic.LoadUint32(p.busy) != 0 {
		panic("test worker panic")
	}
	panic("test inline panic")
}

// log.Crit exits the process. Run the real dispatcher in a child so we can
// distinguish a fatal log from an uncaught panic or a silent return.
func TestDispatchBlockPanic(t *testing.T) {
	const mode = "VINUCHAIN_TEST_DISPATCH_PANIC"
	if path := os.Getenv(mode); path == "inline" || path == "worker" {
		log.Root().SetHandler(log.StreamHandler(os.Stderr, log.LogfmtFormat()))
		bp := &BlockProcessor{wg: new(sync.WaitGroup), blockBusyFlag: new(uint32)}
		bp.blockProc.PostTxTransactor = panickingTransactor{busy: bp.blockBusyFlag}
		if path == "worker" {
			quit := make(chan struct{})
			defer close(quit)
			bp.confirmedEvents = hash.OrderedEvents{{}}
			bp.parallelTasks = workers.New(new(sync.WaitGroup), quit, 1)
			bp.parallelTasks.Start(1)
		}
		bp.dispatchBlock()
		bp.wg.Wait()
		return
	}

	for _, path := range []string{"inline", "worker"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDispatchBlockPanic$")
			cmd.Env = append(os.Environ(), mode+"="+path)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Equal(t, 1, exit.ExitCode(), "%s", out)
			require.Contains(t, string(out), "lvl=crit")
			require.Contains(t, string(out), "Panic in block processing")
			require.Contains(t, string(out), "test "+path+" panic")
		})
	}
}
