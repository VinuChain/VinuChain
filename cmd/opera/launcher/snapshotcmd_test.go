package launcher

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore/evmpruner"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/internal/reexec"
)

// prune-state removes its own temporary files, but no others, and only once
// its arguments are known to be valid: an invalid invocation must leave
// everything it would have touched untouched. It also logs that it is
// excluding the genesis state only when asked to keep it
// (--prune.genesis=false); the true default must not log it. If the `!`
// before ctx.BoolT at the call site were lost, both sides of this would
// flip. --prune.exact must actually select the LevelDB staging path, not
// just be accepted and ignored.
func TestPruneStateKeepsOtherFiles(t *testing.T) {
	const (
		excludingGenesis = "Excluding genesis state from pruning"
		exactLog         = "Initializing LevelDB storage of in-use-keys"
		bloomLog         = "Initializing bloom filter of in-use-keys"
	)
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
	// GORACE=exitcode=0 applies only to this setup console. It suppresses
	// race-related exit failures for this child, including #111.
	// CombinedOutput captures its diagnostics. Remove the override when the
	// go-vinu fix for #111 lands.
	console.Env = append(os.Environ(), "GORACE=exitcode=0")
	consoleOut, err := console.CombinedOutput()
	require.NoError(t, err, string(consoleOut))

	tmp := filepath.Join(datadir, "tmp")
	other := filepath.Join(tmp, "gossip", "CURRENT")
	otherContent := []byte("not this command's file")
	require.NoError(t, os.MkdirAll(filepath.Dir(other), 0700))
	require.NoError(t, os.WriteFile(other, otherContent, 0600))
	for _, tt := range []struct {
		args          string
		log           string
		keepsGenesis  bool
		exact         bool
		ok            bool
		cleansStaging bool
	}{
		{"snapshot prune-state 1 2", "too many arguments", false, false, false, false},
		{"snapshot prune-state --prune.exact", "State pruning successful", false, true, true, true},
		{"snapshot prune-state --prune.genesis=false", "State pruning successful", true, false, true, true},
		{"snapshot prune-state --prune.exact --prune.genesis=false", "State pruning successful", true, true, true, true},
		{"snapshot prune-state", "State pruning successful", false, false, true, true},
	} {
		// left by an interrupted --prune.exact run: a real LevelDB set, so
		// it carries this package's own ownership marker, same as a
		// genuinely interrupted prune would.
		_, closer, err := evmpruner.NewLevelDBSet(filepath.Join(tmp, evmpruner.ExactSetName))
		require.NoError(t, err)
		require.NoError(t, closer.Close())

		out, err := opera(strings.Fields(tt.args)...)
		require.Equal(t, tt.ok, err == nil, out)
		require.Contains(t, out, tt.log)
		if tt.keepsGenesis {
			require.Contains(t, out, excludingGenesis)
		} else {
			require.NotContains(t, out, excludingGenesis)
		}
		if tt.ok {
			if tt.exact {
				require.Contains(t, out, exactLog)
				require.NotContains(t, out, bloomLog)
			} else {
				require.Contains(t, out, bloomLog)
				require.NotContains(t, out, exactLog)
			}
		}
		require.FileExists(t, other)
		content, err := os.ReadFile(other)
		require.NoError(t, err)
		require.Equal(t, otherContent, content, "an unrelated file in tmp must survive byte for byte")
		entries, err := os.ReadDir(tmp)
		require.NoError(t, err)
		if tt.cleansStaging {
			require.Len(t, entries, 1, "only the gossip folder is left")
		} else {
			// An invalid invocation must leave the leftover staging
			// directory exactly as it found it: it never got far enough to
			// even look at it.
			require.Len(t, entries, 2, "the invalid call must not have touched the interrupted prune's leftovers")
			require.DirExists(t, filepath.Join(tmp, evmpruner.ExactSetName))
			require.NoError(t, os.RemoveAll(filepath.Join(tmp, evmpruner.ExactSetName)))
		}
	}

	require.NoError(t, os.RemoveAll(filepath.Dir(other)))
	out, err := opera("snapshot", "prune-state")
	require.NoError(t, err, out)
	require.NoDirExists(t, tmp)
}

// --prune.genesis=false must not silently keep pruning when the genesis
// state it was asked to keep can no longer be found, nor when there's no
// genesis block index recorded at all, nor when the recorded index happens
// to be 0 and Store.GetBlock's own "fake genesis block for compatibility"
// sentinel (a zero root) stands in for the real block. With keepGenesis
// false, none of that may even be looked up: a store with no genesis index
// recorded must still prune by default without panicking.
func TestGenesisKeepRootRequiresTheState(t *testing.T) {
	index := idx.Block(5)
	block := &inter.Block{Root: hash.Hash{0xaa}}
	getBlock := func(n idx.Block) *inter.Block {
		if n == index {
			return block
		}
		return nil
	}
	has := func(from hash.Hash) bool { return from == block.Root }

	root, err := genesisKeepRoot(false, &index, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it")

	root, err = genesisKeepRoot(false, nil, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash{}, root, "not asked to keep it, so a missing index must not even be looked up")

	root, err = genesisKeepRoot(true, &index, getBlock, has)
	require.NoError(t, err)
	require.Equal(t, common.Hash(block.Root), root)

	_, err = genesisKeepRoot(true, nil, getBlock, has)
	require.Error(t, err, "no genesis block index recorded")

	missingIndex := idx.Block(9)
	_, err = genesisKeepRoot(true, &missingIndex, getBlock, has)
	require.Error(t, err, "the index doesn't resolve to a block")

	zero := idx.Block(0)
	zeroRootGetBlock := func(n idx.Block) *inter.Block {
		require.Equal(t, zero, n)
		return &inter.Block{} // Store.GetBlock(0)'s own zero-root sentinel
	}
	_, err = genesisKeepRoot(true, &zero, zeroRootGetBlock, has)
	require.Error(t, err, "a zero root is never a real genesis state to preserve")

	missing := &inter.Block{Root: hash.Hash{0xbb}}
	missingBlockIndex := idx.Block(7)
	_, err = genesisKeepRoot(true, &missingBlockIndex, func(idx.Block) *inter.Block { return missing }, has)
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
