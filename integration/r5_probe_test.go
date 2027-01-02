package integration

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/abft"
	"github.com/Fantom-foundation/lachesis-base/utils/cachescale"

	"github.com/Fantom-foundation/go-opera/gossip"
	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/opera/genesis"
	"github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/vecmt"
)

func r5cfg(layout string, outside map[string]string) Configs {
	preset := Ldb1DBsConfig
	if layout == "pbl" {
		preset = Pbl1DBsConfig
	}
	dbs := preset(func(n uint64) uint64 { return min(n, 8<<20) }, 256)
	for k, r := range dbs.Routing.Table {
		if p, ok := outside[r.Name]; ok && r.Name != "" {
			r.Name = p
			dbs.Routing.Table[k] = r
		}
	}
	return Configs{Opera: gossip.DefaultConfig(cachescale.Identity), OperaStore: gossip.DefaultStoreConfig(cachescale.Identity),
		Lachesis: abft.DefaultConfig(), LachesisStore: abft.DefaultStoreConfig(cachescale.Identity),
		VectorClock: vecmt.DefaultConfig(cachescale.Identity), DBs: dbs}
}

func r5tree(root string) map[string]string {
	m := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			b, _ := os.ReadFile(p)
			m[p] = fmt.Sprintf("%d:%x", len(b), sha256.Sum256(b))[:20]
		}
		return nil
	})
	return m
}

func TestR5Child(t *testing.T) {
	mode := os.Getenv("R5")
	if mode == "" {
		t.Skip()
	}
	out := map[string]string{}
	if os.Getenv("R5MOVED") != "" {
		out[os.Getenv("R5MOVED")] = "../../other/" + os.Getenv("R5MOVED")
	}
	var g *genesis.Genesis
	if mode == "genesis" {
		st := makefakegenesis.FakeGenesisStore(1, utils.ToVC(1), utils.ToVC(1))
		gg := st.Genesis()
		g = &gg
	}
	_, _, gdb, cdb, _, closeDBs := MakeEngine("chaindata", g, r5cfg(os.Getenv("R5LAYOUT"), out))
	fmt.Println("R5 STARTED epoch", gdb.GetEpoch(), "state available", gdb.EvmStore().HasStateDB(gdb.GetBlockState().FinalizedStateRoot))
	fmt.Println("R5 commit (as Service.Stop):", gdb.Commit())
	gdb.Close()
	fmt.Println("R5 close", cdb.Close(), closeDBs())
}

func TestR5(t *testing.T) {
	for _, layout := range []string{"ldb", "pbl"} {
		for _, moved := range []string{"main", "evm-logs"} {
			if layout == "ldb" && moved == "evm-logs" {
				continue
			}
			t.Run(layout+"/"+moved, func(t *testing.T) {
				root := t.TempDir()
				run := func(mode, mv string) {
					c := exec.Command(os.Args[0], "-test.run=^TestR5Child$", "-test.v")
					c.Dir = root
					c.Env = append(os.Environ(), "R5="+mode, "R5LAYOUT="+layout, "R5MOVED="+mv)
					b, err := c.CombinedOutput()
					if len(b) > 2500 {
						b = b[len(b)-2500:]
					}
					fmt.Printf("== %s/%s %s moved=%q exit=%v\n%s\n", layout, moved, mode, mv, err, b)
				}
				typ := map[string]string{"ldb": "leveldb-fsh", "pbl": "pebble-fsh"}[layout]
				run("genesis", "")
				_ = os.MkdirAll(filepath.Join(root, "other"), 0700)
				fmt.Println("move", os.Rename(filepath.Join(root, "chaindata", typ, moved), filepath.Join(root, "other", moved)))
				run("normal-moved", moved)
				if moved == "main" { // wrong disk at chaindata
					_ = os.Rename(filepath.Join(root, "chaindata"), filepath.Join(root, "real"))
					_ = os.MkdirAll(filepath.Join(root, "chaindata", "lost+found"), 0700)
				} else { // the backend directory with gossip isn't mounted, others are
					_ = os.Rename(filepath.Join(root, "chaindata", typ), filepath.Join(root, "real"))
					_ = os.MkdirAll(filepath.Join(root, "chaindata", typ), 0700)
				}
				before := r5tree(filepath.Join(root, "other"))
				run("WRONG-MOUNT", moved)
				after := r5tree(filepath.Join(root, "other"))
				for p, h := range after {
					if before[p] != h {
						fmt.Println("R5 outside changed", filepath.Base(p), before[p], "->", h)
					}
				}
				for p := range before {
					if _, ok := after[p]; !ok {
						fmt.Println("R5 outside removed", filepath.Base(p))
					}
				}
				for p := range r5tree(filepath.Join(root, "chaindata")) {
					rel, _ := filepath.Rel(root, p)
					fmt.Println("R5 created inside", rel)
				}
				if moved == "main" {
					_ = os.Rename(filepath.Join(root, "chaindata"), filepath.Join(root, "wrong"))
					_ = os.Rename(filepath.Join(root, "real"), filepath.Join(root, "chaindata"))
				} else {
					_ = os.Rename(filepath.Join(root, "chaindata", typ), filepath.Join(root, "wrong"))
					_ = os.Rename(filepath.Join(root, "real"), filepath.Join(root, "chaindata", typ))
				}
				run("RESTORED", moved)
			})
		}
	}
}
