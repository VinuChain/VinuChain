package integration

import (
	"os"
	"path"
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

// A first start that fails removes its databases, but not a lost+found folder.
func TestDropAllDBs(t *testing.T) {
	chaindata := path.Join(t.TempDir(), "chaindata")
	MakeDBDirs(chaindata)
	require.True(t, FirstLaunchPending(chaindata))
	other := path.Join(chaindata, "other")
	require.NoError(t, os.WriteFile(other, nil, 0600))
	require.False(t, FirstLaunchPending(chaindata))
	dropAllDBs(chaindata)
	require.NoDirExists(t, chaindata)

	MakeDBDirs(chaindata)
	setGenesisProcessing(chaindata)
	found := path.Join(chaindata, lostAndFound, "#1")
	require.NoError(t, os.Mkdir(path.Dir(found), 0700))
	require.NoError(t, os.WriteFile(found, []byte{1}, 0600))
	dropAllDBsIfInterrupted(chaindata)
	entries, err := os.ReadDir(chaindata)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.FileExists(t, found)
	require.False(t, isInterrupted(chaindata))
	require.True(t, FirstLaunchPending(chaindata))
}
