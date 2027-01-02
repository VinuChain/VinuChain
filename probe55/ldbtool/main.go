// Scratch tool: fills, loads and checks the "main" LevelDB store of a stopped node.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"strconv"

	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/lachesis-base/kvdb/flushable"
	"github.com/syndtr/goleveldb/leveldb"
	"github.com/syndtr/goleveldb/leveldb/filter"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/util"
)

var prefix = []byte("\xfeprobe-base")

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func num(i int) int { n, err := strconv.Atoi(os.Args[i]); must(err); return n }

func key(i int) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(i))
	h := sha256.Sum256(b[:])
	return append(append([]byte{}, prefix...), h[:16]...)
}

// value holds the key number and the round that wrote it, then data made from both.
func value(i, round int) []byte {
	v := make([]byte, 1024)
	_, _ = rand.New(rand.NewSource(int64(round)<<32 + int64(i))).Read(v)
	binary.BigEndian.PutUint64(v, uint64(i))
	binary.BigEndian.PutUint64(v[8:], uint64(round))
	return v
}

func open(o *opt.Options) *leveldb.DB {
	o.Filter = filter.NewBloomFilter(10)
	db, err := leveldb.OpenFile(os.Args[2], o)
	must(err)
	return db
}

func picks(round, base int) []int {
	rng := rand.New(rand.NewSource(int64(round)))
	p := make([]int, 8000+rng.Intn(16000))
	for n := range p {
		p[n] = rng.Intn(base)
	}
	return p
}

// ldbtool fill <db> <keys> <table KiB> | load <db> <keys> <round> | check <db> <keys> <last round>
func main() {
	if os.Args[1] == "dirty" { // as if the node was killed in the middle of a flush
		db := open(&opt.Options{})
		id, err := db.Get(integration.FlushIDKey, nil)
		must(err)
		fmt.Printf("flush ID was %x\n", id)
		must(db.Put(integration.FlushIDKey, append([]byte{flushable.DirtyPrefix}, id[1:]...), &opt.WriteOptions{Sync: true}))
		must(db.Close())
		return
	}
	base := num(3)
	switch os.Args[1] {
	case "fill":
		db := open(&opt.Options{CompactionTableSize: num(4) * opt.KiB, WriteBuffer: 64 * opt.MiB})
		b := new(leveldb.Batch)
		for i := 0; i < base; i++ {
			b.Put(key(i), value(i, 0))
			if b.Len() == 2000 || i == base-1 {
				must(db.Write(b, nil))
				b.Reset()
			}
		}
		must(db.CompactRange(util.Range{}))
		must(db.Close())
	case "load":
		round := num(4)
		db := open(&opt.Options{WriteBuffer: 2 * opt.MiB, DisableSeeksCompaction: true})
		b := new(leveldb.Batch)
		p := picks(round, base)
		for n, i := range p {
			b.Put(key(i), value(i, round))
			if b.Len() == 1000 || n == len(p)-1 {
				must(db.Write(b, &opt.WriteOptions{Sync: n == len(p)-1}))
				b.Reset()
			}
		}
		must(db.Close())
	case "check":
		want := make([]int, base)
		for round := 1; round <= num(4); round++ {
			for _, i := range picks(round, base) {
				want[i] = round
			}
		}
		db := open(&opt.Options{ReadOnly: true})
		it := db.NewIterator(util.BytesPrefix(prefix), nil)
		n, bad := 0, 0
		for it.Next() {
			v := it.Value()
			i, round := int(binary.BigEndian.Uint64(v)), int(binary.BigEndian.Uint64(v[8:]))
			if i >= base || want[i] != round || !bytes.Equal(it.Key(), key(i)) || !bytes.Equal(v, value(i, round)) {
				bad++
			}
			n++
		}
		it.Release()
		must(it.Error())
		must(db.Close())
		fmt.Printf("records: %d of %d, %d wrong\n", n, base, bad)
		if n != base || bad != 0 {
			os.Exit(1)
		}
	}
}
