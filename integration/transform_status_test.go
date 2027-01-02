package integration

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/cachedproducer"
	"github.com/stretchr/testify/require"
)

type closeTestProducer struct {
	kvdb.IterableDBProducer
	closes map[string]int
	fail   map[string]error
}

func (p *closeTestProducer) OpenDB(name string) (kvdb.Store, error) {
	return &cachedproducer.StoreWithFn{CloseFn: func() error {
		p.closes[name]++
		return p.fail[name]
	}}, nil
}

func TestCheckProducerClosesOnceAndReportsErrors(t *testing.T) {
	p := &closeTestProducer{
		closes: make(map[string]int),
		fail:   map[string]error{"a": errors.New("first close"), "b": errors.New("second close")},
	}
	checked := &checkProducer{IterableDBProducer: p}
	a, err := checked.OpenDB("a")
	require.NoError(t, err)
	for _, name := range []string{"b", "c"} {
		_, err := checked.OpenDB(name)
		require.NoError(t, err)
	}
	initErr := errors.New("initialization failed")
	err = errors.Join(initErr, a.Close())
	checked.closeRemaining(&err)
	require.ErrorIs(t, err, initErr)
	require.ErrorIs(t, err, p.fail["a"])
	require.ErrorIs(t, err, p.fail["b"])
	require.Equal(t, map[string]int{"a": 1, "b": 1, "c": 1}, p.closes)
}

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
	require.NoError(t, setGenesisProcessing(dir))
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
	require.NoError(t, setGenesisProcessing(dir))
	unlock, err := LockChaindata(dir)
	require.NoError(t, err)
	defer unlock()
	require.ErrorContains(t, dropAllDBsIfInterrupted(dir), "user-file")
	require.FileExists(t, other)
	require.DirExists(t, known)
	require.True(t, isInterrupted(dir))
	require.ErrorContains(t, CheckTransform(dir), "Another opera process")
}

func TestGenesisCleanupKeepsTypeDirectories(t *testing.T) {
	dir := t.TempDir()
	MakeDBDirs(dir)
	unlock, err := LockChaindata(dir)
	require.NoError(t, err)
	defer unlock()
	parent := filepath.Join(dir, "leveldb-fsh")
	before, err := os.Stat(parent)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(parent, "half-built"), 0700))
	require.NoError(t, dropAllDBs(dir))
	after, err := os.Stat(parent)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "a mounted type directory must stay in place")
	children, err := os.ReadDir(parent)
	require.NoError(t, err)
	require.Empty(t, children)
	require.False(t, isInterrupted(dir))
	require.True(t, FirstLaunchPending(dir))
	require.ErrorContains(t, CheckTransform(dir), "Another opera process")
}

func TestGenesisCleanupRestoresMarker(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions enforced for the current user")
	}
	dir := t.TempDir()
	MakeDBDirs(dir)
	unlock, err := LockChaindata(dir)
	require.NoError(t, err)
	defer unlock()
	// Compaction can fail after the original marker has been removed.
	parent := filepath.Join(dir, "leveldb-fsh")
	first, locked := filepath.Join(parent, "a"), filepath.Join(parent, "b")
	require.NoError(t, os.Mkdir(first, 0700))
	require.NoError(t, os.Mkdir(locked, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "data"), []byte("keep"), 0600))
	require.NoError(t, os.Chmod(locked, 0500))
	t.Cleanup(func() { _ = os.Chmod(locked, 0700) })
	require.False(t, isInterrupted(dir))
	require.Error(t, dropAllDBs(dir))
	require.True(t, isInterrupted(dir))
	require.NoDirExists(t, first)
	require.DirExists(t, locked)
	require.NoError(t, os.Chmod(locked, 0700))
	require.NoError(t, dropAllDBsIfInterrupted(dir))
	require.NoDirExists(t, locked)
	require.DirExists(t, parent)
	require.False(t, isInterrupted(dir))
	require.True(t, FirstLaunchPending(dir))
}

func TestGenesisCleanupRefusesInvalidMarker(t *testing.T) {
	for _, kind := range []string{"nonempty", "directory", "link"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			MakeDBDirs(dir)
			unlock, err := LockChaindata(dir)
			require.NoError(t, err)
			defer unlock()
			data := filepath.Join(dir, "leveldb-fsh", "data")
			require.NoError(t, os.WriteFile(data, []byte("keep"), 0600))
			marker := filepath.Join(dir, "unfinished")
			switch kind {
			case "nonempty":
				require.NoError(t, os.WriteFile(marker, []byte("keep"), 0600))
			case "directory":
				require.NoError(t, os.Mkdir(marker, 0700))
			case "link":
				if err := os.Symlink(data, marker); err != nil {
					t.Skip("needs file links:", err)
				}
			}
			require.Error(t, setGenesisProcessing(dir))
			require.ErrorContains(t, dropAllDBsIfInterrupted(dir), "empty regular file")
			info, err := os.Lstat(marker)
			require.NoError(t, err)
			require.Equal(t, kind == "link", info.Mode()&os.ModeSymlink != 0)
			require.Equal(t, kind == "directory", info.IsDir())
			if kind == "nonempty" {
				contents, err := os.ReadFile(marker)
				require.NoError(t, err)
				require.Equal(t, "keep", string(contents))
			}
			contents, err := os.ReadFile(data)
			require.NoError(t, err)
			require.Equal(t, "keep", string(contents))
		})
	}
}
