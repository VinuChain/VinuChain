package launcher

import (
	"context"
	"crypto/sha256"
	"flag"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/opera/genesis"
)

// A new process resolves the default from its own HOME, including the
// package-level defaults initialized before the command is parsed.
func TestGenesisMarkerStopsDatabaseCommands(t *testing.T) {
	commands := [][]string{
		{"db", "transform"}, {"db", "heal", "--experimental"}, {"db", "compact"},
		{"export", "genesis", "dry-run"}, {"check", "evm"},
		{"export", "genesis", "--export.evm.exclude", "exclusion", "dry-run"},
		{"export", "evm-keys", "output"}, {"export", "events", "output"},
		{"import", "evm", "input"}, {"import", "txtraces", "input"},
		{"export", "txtraces", "output"}, {"delete", "txtraces", "1", "2"},
		{"snapshot", "prune-state"}, {"snapshot", "verify-state"},
		{"snapshot", "traverse-state"}, {"snapshot", "traverse-rawstate"},
		{"snapshot", "prune-gossip"}, {"snapshot", "prune-receipts"},
	}
	for _, args := range commands {
		for _, mode := range []string{"default", "explicit"} {
			t.Run(mode+"/"+strings.Join(args, " "), func(t *testing.T) {
				if mode == "default" && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") {
					t.Skip("Linux default directory selection")
				}
				home := t.TempDir()
				old := mkDBSkeleton(t, mkChainState(t, filepath.Join(home, ".opera")))
				current := mkDBSkeleton(t, mkChainState(t, mkInterrupted(t, filepath.Join(home, ".vinuchain"))))
				for _, dir := range []string{old, current} {
					tmp := filepath.Join(dir, "tmp")
					require.NoError(t, os.Mkdir(tmp, 0700))
					require.NoError(t, os.WriteFile(filepath.Join(tmp, "keep"), []byte(dir), 0600))
				}
				before := markerFiles(t, home)
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				argv := args
				if mode == "explicit" {
					argv = append([]string{"--datadir", current}, args...)
				}
				cmd := osexec.CommandContext(ctx, os.Args[0], argv...)
				cmd.Args[0] = "opera-test"
				cmd.Dir = home
				cmd.Env = append(os.Environ(), "HOME="+home, "USERPROFILE="+home, "LOCALAPPDATA="+home)
				out, err := cmd.CombinedOutput()
				require.NoError(t, ctx.Err())
				require.Equal(t, before, markerFiles(t, home), "%s", out)
				var exit *osexec.ExitError
				require.ErrorAs(t, err, &exit, "%s", out)
				require.Equal(t, 1, exit.ExitCode(), "%s", out)
				require.Contains(t, string(out), filepath.Join(current, "chaindata", "unfinished"))
				require.Contains(t, string(out), "new, empty datadir")
				require.NotContains(t, string(out), "WARNING: DATA RACE")
			})
		}
	}
}

func markerFiles(t *testing.T, home string) map[string][sha256.Size]byte {
	t.Helper()
	entries := make(map[string][sha256.Size]byte)
	require.NoError(t, fs.WalkDir(os.DirFS(home), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			entries[name+"/"] = [sha256.Size]byte{}
			return nil
		}
		content, err := os.ReadFile(filepath.Join(home, name))
		entries[name] = sha256.Sum256(content)
		return err
	}))
	return entries
}

func TestGenesisMarkerBeforePresetSelection(t *testing.T) {
	if flag.NArg() == 1 && flag.Arg(0) == "preset-child" {
		dir, err := os.Getwd()
		require.NoError(t, err)
		f, err := os.Create(filepath.Join(dir, "preset.g"))
		require.NoError(t, err)
		header := genesis.Header{NetworkName: "test"}
		w := newUnitWriter(f)
		require.NoError(t, w.Start(header, "brs", dir))
		_, err = w.Write([]byte("fixture"))
		require.NoError(t, err)
		h, err := w.Flush()
		require.NoError(t, err)
		require.NoError(t, f.Close())
		// Only this subprocess trusts the synthetic, superseded preset.
		AllowedOperaGenesis = []GenesisTemplate{{
			Name: "old fixture", Header: header, Hashes: genesis.Hashes{"brs": h}, SupersededBy: "new fixture",
		}}
		flags := flag.NewFlagSet("preset", flag.ContinueOnError)
		flags.String(GenesisFlag.Name, "", "")
		require.NoError(t, flags.Parse([]string{"--" + GenesisFlag.Name, f.Name()}))
		store := mayGetGenesisStore(cli.NewContext(cli.NewApp(), flags, nil), dir)
		if store != nil {
			require.NoError(t, store.Close())
		}
		return
	}
	for _, kind := range []string{"unmarked", "bare marker", "marker and data"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if kind != "unmarked" {
				mkInterrupted(t, dir)
			}
			if kind == "marker and data" {
				mkChainState(t, dir)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestGenesisMarkerBeforePresetSelection$", "--", "preset-child")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			var exit *osexec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Equal(t, 1, exit.ExitCode(), "%s", out)
			if kind == "unmarked" {
				require.Contains(t, string(out), "superseded and unsafe for fresh installs")
				return
			}
			require.Contains(t, string(out), filepath.Join(dir, "chaindata", "unfinished"))
			require.Contains(t, string(out), "new, empty datadir")
			require.NotContains(t, string(out), "already carries chain state")
		})
	}
}
