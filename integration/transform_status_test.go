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
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, ".opera.lock"), 0700))
	err := CheckTransform(dir)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "Another opera process")
}

func TestLockChaindataPreservesExistingFile(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, ".opera.lock")
	require.NoError(t, os.WriteFile(name, []byte("other data"), 0600))
	require.Error(t, CheckTransform(dir))
	require.False(t, FirstLaunchPending(dir))
	data, err := os.ReadFile(name)
	require.NoError(t, err)
	require.Equal(t, "other data", string(data))
	require.NoError(t, os.Remove(name))
	target := filepath.Join(t.TempDir(), "target")
	require.NoError(t, os.WriteFile(target, nil, 0600))
	if err := os.Symlink(target, name); err != nil {
		t.Skip("needs file links:", err)
	}
	require.Error(t, CheckTransform(dir))
	require.False(t, FirstLaunchPending(dir))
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

func TestLockChaindataReadOnlyParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs Unix permissions")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "shared")
	require.NoError(t, os.Mkdir(dir, 0700))
	alias := filepath.Join(t.TempDir(), "chaindata")
	require.NoError(t, os.Symlink(dir, alias))
	require.NoError(t, os.Chmod(parent, 0555))
	t.Cleanup(func() { require.NoError(t, os.Chmod(parent, 0700)) })
	unlock, err := LockChaindata(alias)
	require.NoError(t, err)
	defer unlock()
	require.NoFileExists(t, dir+".lock")
	require.ErrorContains(t, CheckTransform(dir), "Another opera process")
	require.True(t, FirstLaunchPending(alias))
}

func TestLockChaindataGenesisRestart(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "chaindata")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skip("needs directory links:", err)
	}
	checkGenesisRestart(t, dir, alias, true)
}

func checkGenesisRestart(t *testing.T, dir, alias string, linkedRoot bool) {
	t.Helper()
	MakeDBDirs(dir)
	old := filepath.Join(dir, "leveldb-fsh", "partial")
	require.NoError(t, os.Mkdir(old, 0700))
	setGenesisProcessing(dir)
	require.True(t, isInterrupted(dir))
	func() {
		unlock, err := LockChaindata(alias)
		require.NoError(t, err)
		defer unlock()
		if linkedRoot {
			// Never delete the contents of a linked root. A restart from
			// the physical path must still exclude users of both names.
			require.ErrorContains(t, dropAllDBsIfInterrupted(alias), "linked chaindata")
			require.DirExists(t, old)
			require.True(t, isInterrupted(dir))
			require.ErrorContains(t, CheckTransform(alias), "Another opera process")
			require.ErrorContains(t, CheckTransform(dir), "Another opera process")
			require.NoError(t, dropAllDBsIfInterrupted(dir))
		} else {
			require.NoError(t, dropAllDBsIfInterrupted(alias))
		}
		require.ErrorContains(t, CheckTransform(alias), "Another opera process")
		require.ErrorContains(t, CheckTransform(dir), "Another opera process")
		require.NoDirExists(t, old)
		require.False(t, isInterrupted(dir))
		require.True(t, FirstLaunchPending(alias))
		MakeDBDirs(alias)
		require.True(t, FirstLaunchPending(dir))
		physical, err := os.Stat(dir)
		require.NoError(t, err)
		linked, err := os.Stat(alias)
		require.NoError(t, err)
		require.True(t, os.SameFile(physical, linked))
		require.ErrorContains(t, CheckTransform(alias), "Another opera process")
		require.ErrorContains(t, CheckTransform(dir), "Another opera process")
	}()
	require.NoError(t, CheckTransform(alias))
	require.NoError(t, CheckTransform(dir))
}

func TestGenesisRestartKeepsUnknownFiles(t *testing.T) {
	dir := t.TempDir()
	MakeDBDirs(dir)
	known := filepath.Join(dir, "leveldb-fsh", "partial")
	other := filepath.Join(dir, "user-file")
	require.NoError(t, os.Mkdir(known, 0700))
	require.NoError(t, os.WriteFile(other, []byte("keep"), 0600))
	setGenesisProcessing(dir)
	unlock, err := LockChaindata(dir)
	require.NoError(t, err)
	defer unlock()
	require.ErrorContains(t, dropAllDBsIfInterrupted(dir), "user-file")
	require.FileExists(t, other)
	require.DirExists(t, known)
	require.True(t, isInterrupted(dir))
	require.ErrorContains(t, CheckTransform(dir), "Another opera process")
}
