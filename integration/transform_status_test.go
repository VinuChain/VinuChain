package integration

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLockChaindata(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "node")
	dir := filepath.Join(data, "chaindata")
	unlock, err := LockChaindata(dir)
	require.NoError(t, err)
	busy := CheckTransform(dir)
	unlock()
	require.ErrorContains(t, busy, "Another opera process")
	require.NoError(t, CheckTransform(dir))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(data)
		require.NoError(t, err)
		require.Zero(t, info.Mode().Perm()&0077)
	}
}

func TestLockChaindataReportsFilesystemErrors(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "chaindata.lock"), 0700))
	err := CheckTransform(filepath.Join(root, "chaindata"))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "Another opera process")
}
