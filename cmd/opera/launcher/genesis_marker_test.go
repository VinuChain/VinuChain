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

	"github.com/Fantom-foundation/go-opera/integration"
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
	if flag.NArg() == 2 && flag.Arg(0) == "preset-child" {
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
		cfg := &config{DBs: integration.Ldb1DBsConfig(func(n uint64) uint64 { return n }, 256)}
		cfg.Node.DataDir = dir
		store := mayGetGenesisStore(cli.NewContext(cli.NewApp(), flags, nil), cfg)
		require.NotNil(t, store)
		if flag.Arg(1) == "became empty" {
			// The preset was accepted for a restart. Before the engine
			// opens anything, the directory is replaced by an empty one.
			data := filepath.Join(dir, "chaindata")
			require.NoError(t, os.Rename(data, filepath.Join(dir, "preserved")))
			require.NoError(t, os.Mkdir(data, 0700))
			g := store.Genesis()
			integration.MakeEngine(data, &g, cfg.AppConfigs())
			t.Fatal("initialized an empty directory from a superseded preset")
		}
		if store != nil {
			require.NoError(t, store.Close())
		}
		return
	}
	for _, kind := range []string{"unmarked", "bare marker", "marker and data", "unreadable", "restart", "became empty"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if kind == "unreadable" {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires Unix directory permissions")
				}
				blocked := filepath.Join(dir, "chaindata", "leveldb-fsh")
				require.NoError(t, os.MkdirAll(blocked, 0700))
				t.Cleanup(func() { _ = os.Chmod(blocked, 0700) })
				require.NoError(t, os.Chmod(blocked, 0300))
			} else if kind == "restart" || kind == "became empty" {
				mkChainState(t, dir)
			} else if kind != "unmarked" {
				mkInterrupted(t, dir)
			}
			if kind == "marker and data" {
				mkChainState(t, dir)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestGenesisMarkerBeforePresetSelection$", "--", "preset-child", kind)
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if kind == "restart" {
				require.NoError(t, err, "%s", out)
				require.FileExists(t, filepath.Join(dir, "chaindata", "CURRENT"))
				return
			}
			var exit *osexec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Equal(t, 1, exit.ExitCode(), "%s", out)
			if kind == "unreadable" {
				require.Contains(t, string(out), "cannot inspect chain data")
				require.Contains(t, string(out), "leveldb-fsh")
				return
			}
			if kind == "became empty" {
				require.FileExists(t, filepath.Join(dir, "preserved", "CURRENT"))
				entries, err := os.ReadDir(filepath.Join(dir, "chaindata"))
				require.NoError(t, err)
				require.Empty(t, entries)
			}
			if kind == "unmarked" || kind == "became empty" {
				require.Contains(t, string(out), "superseded and unsafe for fresh installs")
				require.Contains(t, string(out), "new fixture")
				return
			}
			require.Contains(t, string(out), filepath.Join(dir, "chaindata", "unfinished"))
			require.Contains(t, string(out), "new, empty datadir")
			require.NotContains(t, string(out), "already carries chain state")
		})
	}
}

// export genesis and prune-state remove the datadir's tmp. An interrupted db
// transform can leave the only copy of a store there.
func TestTransformLeftoversStopCommands(t *testing.T) {
	for _, args := range [][]string{{"export", "genesis", "dry-run"}, {"snapshot", "prune-state"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := t.TempDir()
			store := filepath.Join(dir, "tmp", "leveldb-drc", "gossip")
			require.NoError(t, os.MkdirAll(store, 0700))
			kept := filepath.Join(store, "CURRENT")
			require.NoError(t, os.WriteFile(kept, []byte("only copy"), 0600))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := osexec.CommandContext(ctx, os.Args[0], append([]string{"--datadir", dir}, args...)...)
			cmd.Args[0] = "opera-test"
			out, err := cmd.CombinedOutput()
			var exit *osexec.ExitError
			require.ErrorAs(t, err, &exit, "%s", out)
			require.Contains(t, string(out), "interrupted db transform")
			content, err := os.ReadFile(kept)
			require.NoError(t, err)
			require.Equal(t, "only copy", string(content))
		})
	}
}
