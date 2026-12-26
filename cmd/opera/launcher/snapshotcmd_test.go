package launcher

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/internal/reexec"
)

// prune-state removes its own temporary files, but no others. It also logs
// that it is excluding the genesis state only when asked to keep it
// (--prune.genesis=false); the true default must not log it. If the `!`
// before ctx.BoolT at the call site were lost, both sides of this would flip.
func TestPruneStateKeepsOtherFiles(t *testing.T) {
	const excludingGenesis = "Excluding genesis state from pruning"
	datadir := t.TempDir()
	opera := func(args ...string) (string, error) {
		cmd := osexec.Command(reexec.Self())
		cmd.Args = append([]string{"opera-test", "--datadir", datadir, "--fakenet", "0/1"}, args...)
		cmd.Stdin = strings.NewReader("exit\n")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	console := osexec.Command(reexec.Self())
	console.Args = append([]string{"opera-test", "--datadir", datadir, "--fakenet", "0/1"},
		"--port", "0", "--maxpeers", "0", "--nodiscover", "--nat", "none", "console")
	console.Stdin = strings.NewReader("exit\n")
	// GORACE=exitcode=0: the known console race (#111) still prints for this
	// setup call, but no longer fails it; every other call below keeps the
	// race detector live, so a real race in the pruning code still fails the
	// job. Remove this once #111's own fix lands.
	console.Env = append(os.Environ(), "GORACE=exitcode=0")
	consoleOut, err := console.CombinedOutput()
	require.NoError(t, err, string(consoleOut))

	tmp := filepath.Join(datadir, "tmp")
	other := filepath.Join(tmp, "gossip", "CURRENT")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0700))
	require.NoError(t, os.WriteFile(other, nil, 0600))
	for _, tt := range []struct {
		args         string
		log          string
		keepsGenesis bool
		ok           bool
	}{
		{"snapshot prune-state 1 2", "too many arguments", false, false},
		{"snapshot prune-state --prune.exact", "State pruning successful", false, true},
		{"snapshot prune-state --prune.genesis=false", "State pruning successful", true, true},
		{"snapshot prune-state", "State pruning successful", false, true},
	} {
		// left by an interrupted prune
		require.NoError(t, os.MkdirAll(filepath.Join(tmp, evmpruner.ExactSetName), 0700))

		out, err := opera(strings.Fields(tt.args)...)
		require.Equal(t, tt.ok, err == nil, out)
		require.Contains(t, out, tt.log)
		if tt.keepsGenesis {
			require.Contains(t, out, excludingGenesis)
		} else {
			require.NotContains(t, out, excludingGenesis)
		}
		require.FileExists(t, other)
		entries, err := os.ReadDir(tmp)
		require.NoError(t, err)
		require.Len(t, entries, 1, "only the other folder is left")
	}

	require.NoError(t, os.RemoveAll(filepath.Dir(other)))
	out, err := opera("snapshot", "prune-state")
	require.NoError(t, err, out)
	require.NoDirExists(t, tmp)
}

// --prune.genesis=false must not silently keep pruning when the genesis
// state it was asked to keep can no longer be found.
func TestGenesisKeepRootRequiresTheState(t *testing.T) {
	block := &inter.Block{Root: hash.Hash{0xaa}}
	has := func(from hash.Hash) bool { return from == block.Root }

	root, err := genesisKeepRoot(false, block, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it")

	root, err = genesisKeepRoot(true, block, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash(block.Root), root)

	_, err = genesisKeepRoot(true, nil, has)
	require.Error(t, err, "no genesis block to keep")

	missing := &inter.Block{Root: hash.Hash{0xbb}}
	_, err = genesisKeepRoot(true, missing, has)
	require.Error(t, err, "the state isn't there to keep")
}

// removeTmpDirIfEmptyAndReal must skip a symbolic link entirely, never call
// os.Remove on one: that call would only unlink the link itself, leaving its
// target and target's files exactly where they are, just unreachable by that
// path, which is not what the function is for.
func TestRemoveTmpDirIfEmptyAndRealSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	require.NoError(t, os.Mkdir(target, 0700))
	kept := filepath.Join(target, "kept")
	require.NoError(t, os.WriteFile(kept, []byte("data"), 0600))

	link := filepath.Join(dir, "tmp")
	require.NoError(t, os.Symlink(target, link))

	removeTmpDirIfEmptyAndReal(link)

	require.FileExists(t, kept, "the symlink's target is untouched")
	_, err := os.Lstat(link)
	require.NoError(t, err, "the symlink itself is left alone too")
}

func TestRemoveTmpDirIfEmptyAndRealRemovesARealEmptyDir(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, "tmp")
	require.NoError(t, os.Mkdir(tmp, 0700))

	removeTmpDirIfEmptyAndReal(tmp)

	require.NoDirExists(t, tmp)
}
