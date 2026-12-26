package integration

import (
	"os"
	"path"
	"runtime"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/abft"
	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/vecmt"
)

// The node only uses its own databases in chaindata. It starts for the first time
// and again when there is a lost+found folder that it can't read, and it doesn't
// look for the file of an interrupted prune.
func TestMakeEngineIgnoresOtherFiles(t *testing.T) {
	chaindata := path.Join(t.TempDir(), "chaindata")
	genesis := makefakegenesis.FakeGenesisStore(1, utils.ToVC(1), utils.ToVC(1)).Genesis()
	cfg := Configs{
		Opera:         gossip.DefaultConfig(cachescale.Identity),
		OperaStore:    gossip.DefaultStoreConfig(cachescale.Identity),
		Lachesis:      abft.DefaultConfig(),
		LachesisStore: abft.DefaultStoreConfig(cachescale.Identity),
		VectorClock:   vecmt.DefaultConfig(cachescale.Identity),
		DBs:           DefaultDBsConfig(cachescale.Identity.U64, 512),
	}
	start := func(first bool) {
		require.Equal(t, first, FirstLaunchPending(chaindata))
		MakeDBDirs(chaindata)
		_, _, gdb, cdb, _, closeDBs, err := makeEngine(chaindata, &genesis, first, cfg)
		require.NoError(t, err)
		gdb.Close()
		require.NoError(t, cdb.Close())
		require.NoError(t, closeDBs())
	}
	require.NoError(t, os.Mkdir(chaindata, 0700))
	require.NoError(t, os.Mkdir(path.Join(chaindata, lostAndFound), 0))
	start(true)
	start(false)

	prune := path.Join(chaindata, "statebloom."+common.Hash{1}.Hex()+".bf.gz")
	require.NoError(t, os.WriteFile(prune, nil, 0600))
	start(false)
}

// A first start that fails removes its own databases, but never an
// unrelated file or folder it finds alongside them, and never a lost+found
// folder either way.
func TestDropAllDBs(t *testing.T) {
	chaindata := path.Join(t.TempDir(), "chaindata")
	MakeDBDirs(chaindata)
	require.True(t, FirstLaunchPending(chaindata))
	other := path.Join(chaindata, "backup")
	require.NoError(t, os.WriteFile(other, []byte("not this node's"), 0600))
	require.False(t, FirstLaunchPending(chaindata))
	require.Error(t, dropAllDBs(chaindata), "an unrecognized entry must refuse, not guess")
	require.FileExists(t, other, "refusing must not have deleted anything else either")
	require.DirExists(t, path.Join(chaindata, "leveldb-fsh"))
	require.NoError(t, os.Remove(other))
	require.NoError(t, dropAllDBs(chaindata))
	require.NoDirExists(t, chaindata)

	MakeDBDirs(chaindata)
	setGenesisProcessing(chaindata)
	found := path.Join(chaindata, lostAndFound, "#1")
	require.NoError(t, os.Mkdir(path.Dir(found), 0700))
	require.NoError(t, os.WriteFile(found, []byte{1}, 0600))
	require.NoError(t, dropAllDBsIfInterrupted(chaindata))
	entries, err := os.ReadDir(chaindata)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.FileExists(t, found)
	require.False(t, isInterrupted(chaindata))
	require.True(t, FirstLaunchPending(chaindata))
}

// The marker goes last: when a database can't be removed, the next start must
// still see an unfinished first start and try again.
func TestDropAllDBsKeepsTheMarkerWhenARemovalFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory whose contents can't be removed")
	}
	chaindata := path.Join(t.TempDir(), "chaindata")
	MakeDBDirs(chaindata)
	setGenesisProcessing(chaindata)
	locked := path.Join(chaindata, "leveldb-fsh", "locked")
	require.NoError(t, os.Mkdir(locked, 0700))
	require.NoError(t, os.WriteFile(path.Join(locked, "file"), nil, 0600))
	require.NoError(t, os.Chmod(locked, 0500))
	t.Cleanup(func() { _ = os.Chmod(locked, 0700) })

	require.Error(t, dropAllDBs(chaindata))
	require.True(t, isInterrupted(chaindata), "the marker must survive a failed removal")

	require.NoError(t, os.Chmod(locked, 0700))
	require.NoError(t, dropAllDBsIfInterrupted(chaindata))
	require.NoDirExists(t, chaindata)
}

// dropAllDBs must refuse a symlinked chaindataDir rather than clean up
// whatever its target actually holds.
func TestDropAllDBsRefusesASymlinkedChaindata(t *testing.T) {
	dir := t.TempDir()
	target := path.Join(dir, "target")
	MakeDBDirs(target)
	setGenesisProcessing(target)
	outside := path.Join(target, "leveldb-fsh", "someone-elses-file")
	require.NoError(t, os.WriteFile(outside, []byte("do not touch"), 0600))

	link := path.Join(dir, "chaindata")
	require.NoError(t, os.Symlink(target, link))

	require.Error(t, dropAllDBs(link))
	require.FileExists(t, outside, "the symlink's target must be untouched")
	_, err := os.Lstat(link)
	require.NoError(t, err, "the symlink itself is left alone too")
}

// dropAllDBsIfInterrupted does nothing to a healthy, already-initialized
// node, a lost+found folder or a symlinked chaindataDir included: it must
// never even look at those unless the "unfinished" marker says this is an
// interrupted first start.
func TestDropAllDBsIfInterruptedLeavesAHealthyNodeAlone(t *testing.T) {
	dir := t.TempDir()
	target := path.Join(dir, "target")
	MakeDBDirs(target)
	require.NoError(t, os.Mkdir(path.Join(target, lostAndFound), 0700))
	kept := path.Join(target, "leveldb-fsh", "real-data")
	require.NoError(t, os.WriteFile(kept, []byte("state"), 0600))

	link := path.Join(dir, "chaindata")
	require.NoError(t, os.Symlink(target, link))

	require.False(t, isInterrupted(link))
	require.NoError(t, dropAllDBsIfInterrupted(link))
	require.FileExists(t, kept)
}
