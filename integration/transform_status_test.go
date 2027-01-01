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

func TestLockChaindataTrailingSeparator(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chaindata")
	unlock, err := LockChaindata(dir + string(os.PathSeparator))
	require.NoError(t, err)
	defer unlock()
	require.ErrorContains(t, CheckTransform(dir), "Another opera process")
	require.True(t, FirstLaunchPending(dir))
}

func TestLockChaindataAliases(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "shared")
	require.NoError(t, os.Mkdir(dir, 0700))
	first := filepath.Join(root, "a", "chaindata")
	second := filepath.Join(root, "b", "chaindata")
	for _, alias := range []string{first, second} {
		require.NoError(t, os.Mkdir(filepath.Dir(alias), 0700))
		if err := os.Symlink(dir, alias); err != nil {
			t.Skip("needs directory links:", err)
		}
	}
	unlock, err := LockChaindata(first)
	require.NoError(t, err)
	busyAlias := CheckTransform(second)
	busyPhysical := CheckTransform(dir)
	unlock()
	require.ErrorContains(t, busyAlias, "Another opera process")
	require.ErrorContains(t, busyPhysical, "Another opera process")
	require.NoError(t, CheckTransform(second))
	require.True(t, FirstLaunchPending(dir))
}

func TestLockChaindataMissingLinkTarget(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "chaindata")
	if err := os.Symlink(filepath.Join(root, "missing"), dir); err != nil {
		t.Skip("needs directory links:", err)
	}
	require.Error(t, CheckTransform(dir))
	require.NoFileExists(t, dir+".lock")
}
