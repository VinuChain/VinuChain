package launcher

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/inter"
)

// --prune.genesis=false must never go on without a genesis state to keep.
func TestGenesisRootToKeep(t *testing.T) {
	index := idx.Block(1)
	block := func(b *inter.Block) func(idx.Block) *inter.Block {
		return func(idx.Block) *inter.Block { return b }
	}
	root, err := genesisRootToKeep(&index, block(&inter.Block{Root: hash.Hash{1}}))
	require.NoError(t, err)
	require.Equal(t, common.Hash{1}, root)

	for _, get := range []func() (common.Hash, error){
		func() (common.Hash, error) { return genesisRootToKeep(nil, block(&inter.Block{Root: hash.Hash{1}})) },
		func() (common.Hash, error) { return genesisRootToKeep(&index, block(nil)) },
		func() (common.Hash, error) { return genesisRootToKeep(&index, block(&inter.Block{})) },
	} {
		_, err := get()
		require.ErrorIs(t, err, evmpruner.ErrGenesisIncomplete)
	}
}

// A node starts without searching chaindata, and prune-state removes its own
// files from <datadir>/tmp and no others.
func TestPruneStateCommand(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) *testcli {
		cli := exec(t, append([]string{"--datadir", dir, "--fakenet", "0/1", "--port", "0",
			"--maxpeers", "0", "--nodiscover", "--nat", "none"}, args...)...)
		cli.Cleanup = nil // the datadir is used again
		return cli
	}
	startNode := func() {
		cli := run("--exec", "1", "console")
		cli.Expect(`
1
`)
		cli.ExpectExit()
		require.Zero(t, cli.ExitStatus())
	}
	startNode()

	write := func(name string) string {
		file := filepath.Join(dir, "tmp", name)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0700))
		require.NoError(t, os.WriteFile(file, nil, 0600))
		return file
	}
	filter := write("statebloom." + common.Hash{0xab}.Hex() + ".bf.gz")
	other := write("leveldb-fsh/gossip/CURRENT")
	for _, flags := range [][]string{{"--prune.genesis=false"}, {"--prune.exact"}} {
		cli := run(append([]string{"snapshot", "prune-state", "--bloomfilter.size", "256"}, flags...)...)
		cli.ExpectExit()
		require.Zero(t, cli.ExitStatus(), flags)
		require.NoFileExists(t, filter)
		require.NoDirExists(t, filepath.Join(dir, "tmp", evmpruner.ExactSetName))
		require.FileExists(t, other)
	}

	// A start that walked chaindata would fail on a folder it can't read.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadable := filepath.Join(dir, "chaindata", "unreadable")
		require.NoError(t, os.Mkdir(unreadable, 0))
		defer func() { _ = os.Chmod(unreadable, 0700) }()
		startNode()
	}
}
