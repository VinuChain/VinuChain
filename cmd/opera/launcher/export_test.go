package launcher

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

// The last data of a gzipped export is written when the file is closed. An error
// at that point must not be lost.
func TestExportEventsReportsFailedClose(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /dev/full, where every write fails")
	}
	datadir, _ := newNetwork(t, 1)
	file := filepath.Join(t.TempDir(), "events.gz")
	require.NoError(t, os.Symlink("/dev/full", file))

	export := exec(t, "--datadir", datadir+"1", "export", "events", file)
	export.ExpectExit()
	require.Equal(t, 1, export.ExitStatus())
	require.Contains(t, export.StderrText(), "no space left on device")
}
