//go:build windows

package launcher

import "testing"

// mkfifoForTest skips the test: Windows has no filesystem path for a named
// pipe that os.Open/os.OpenFile can use the way exportTraceToFile does.
func mkfifoForTest(t *testing.T, path string) {
	t.Helper()
	t.Skip("named pipes are not available via a path on Windows")
}
