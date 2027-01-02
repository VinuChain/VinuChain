//go:build !windows

package launcher

import (
	"syscall"
	"testing"
)

// mkfifoForTest creates a named pipe at path, for a test that writes an
// export to it and reads the result back without ever creating a regular
// file.
func mkfifoForTest(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("failed to create a named pipe at %s: %v", path, err)
	}
}
