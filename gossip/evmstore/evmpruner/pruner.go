// Copyright 2020 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package evmpruner

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/state/snapshot"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethdb"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/trie"

	"github.com/Fantom-foundation/go-opera/gossip/evmstore"
)

const (
	// ExactSetName is the folder that `prune-state --prune.exact` uses for the
	// keys of the state that it keeps.
	ExactSetName = "keys-in-use"

	// rangeCompactionThreshold is the minimal deleted entry number for
	// triggering range compaction. It's a quite arbitrary number but just
	// to avoid triggering range compaction because of small deletion.
	rangeCompactionThreshold = 100000

	// ownerMarkerName is written inside the --prune.exact staging directory
	// (ExactSetName) when this package creates it, so a later cleanup can
	// tell a directory it made from an unrelated one that merely shares the
	// name.
	ownerMarkerName = ".owned-by-prune-state"
)

// oldBloomFile matches the one file name earlier releases ever wrote for the
// bloom filter: hash.Hex() always produces a lowercase "0x"-prefixed string,
// so a name spelled any other way, or that is a directory rather than a
// plain file, was never written by this package and is left alone.
var oldBloomFile = regexp.MustCompile(`^statebloom\.0x[0-9a-f]{64}\.bf\.gz(\.tmp)?$`)

// Pruner is an offline tool to prune the stale state with the
// help of the snapshot. The workflow of pruner is very simple:
//
//   - iterate the snapshot, reconstruct the relevant state
//   - iterate the database, delete all other state entries which
//     don't belong to the target state and the genesis state
//
// It can take several hours(around 2 hours for mainnet) to finish
// the whole pruning work. It's recommended to run this offline tool
// periodically in order to release the disk usage and improve the
// disk read performance to some extent.
type Pruner struct {
	db          ethdb.Database
	stateBloom  StateBloom
	root        common.Hash
	genesisRoot common.Hash
	snaptree    *snapshot.Tree
}

type StateBloom interface {
	ethdb.KeyValueWriter
	Contain(key []byte) (bool, error)
}

// keySet is a StateBloom that remembers the first failed write. The code that
// fills it with the keys of a state ignores such errors.
type keySet struct {
	StateBloom
	mu  sync.Mutex
	err error
}

func (s *keySet) Put(key, value []byte) error {
	err := s.StateBloom.Put(key, value)
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.err == nil {
			s.err = err
		}
	}
	return err
}

func (s *keySet) writeError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func NewProbabilisticSet(bloomSize uint64) (StateBloom, error) {
	// Sanitize the bloom filter size if it's too small.
	if bloomSize < 256 {
		log.Warn("Sanitizing bloomfilter size", "provided(MB)", bloomSize, "updated(MB)", 256)
		bloomSize = 256
	}
	return newStateBloomWithSize(bloomSize)
}

// hasOwnerMarker reports whether dir carries the marker this package writes
// into a --prune.exact staging directory it creates.
func hasOwnerMarker(dir string) (bool, error) {
	info, err := os.Lstat(filepath.Join(dir, ownerMarkerName))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular(), nil
}

// RemoveUnfinished removes the files of a prune from a real, non-symlinked
// dir. After an interruption, the next prune starts from the beginning.
// That is safe, because a prune only deletes what the head state doesn't
// need, so it can build its set of keys again.
//
// It removes only the exact entries this package itself ever writes to dir,
// by their exact name and type: the ExactSetName staging directory, only
// when it is a real directory and carries this package's own ownership
// marker, and the old bloom-filter file this package used to write
// directly here, only as a regular file. Anything else, including a
// matching name of the wrong type, is left alone rather than guessed at:
// other commands use this same folder too, and it can hold the only copy
// of a database after an interrupted one.
func RemoveUnfinished(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to look for the files of an interrupted prune: %s is a symlink", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type target struct {
		name string
		dir  bool
	}
	var remove []target
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == ExactSetName:
			if !entry.IsDir() {
				return fmt.Errorf("refusing to remove %s: it is not a directory", filepath.Join(dir, name))
			}
			owned, err := hasOwnerMarker(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			if !owned {
				return fmt.Errorf("refusing to remove %s: it has no %s marker of this package's own making", filepath.Join(dir, name), ownerMarkerName)
			}
			remove = append(remove, target{name, true})
		case oldBloomFile.MatchString(name):
			if !entry.Type().IsRegular() {
				return fmt.Errorf("refusing to remove %s: it is not a regular file", filepath.Join(dir, name))
			}
			remove = append(remove, target{name, false})
		}
	}
	for _, t := range remove {
		log.Info("Removing the temporary keys of a prune", "name", t.name)
		full := filepath.Join(dir, t.name)
		if t.dir {
			err = os.RemoveAll(full)
		} else {
			err = os.Remove(full)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// NewPruner creates the pruner instance.
func NewPruner(db ethdb.Database, genesisRoot, root common.Hash, stateBloom StateBloom) (*Pruner, error) {
	snaptree, err := snapshot.New(db, trie.NewDatabase(db), 256, root, false, false, false)
	if err != nil {
		return nil, err // The relevant snapshot(s) might not exist
	}
	return &Pruner{
		db:          db,
		stateBloom:  stateBloom,
		root:        root,
		genesisRoot: genesisRoot,
		snaptree:    snaptree,
	}, nil
}

// deleteStaleTrieNodes deletes all stale trie nodes in the disk. With the
// help of state bloom the trie nodes(and codes) belong to the active state
// will be filtered out. A very small part of stale tries will also be
// filtered because of the false-positive rate of bloom filter. But the
// assumption is held here that the false-positive is low enough(~0.05%). The
// probablity of the dangling node is the state root is super low. So the
// dangling nodes in theory will never ever be visited again.
//
// The iterator is released exactly once, on every return path, by the single
// deferred call below: it always closes over whatever iterator the local
// variable currently names, including the one created mid-loop to let the
// compactor reclaim a written batch. Release it again here and the table
// iterator panics on the double release.
func deleteStaleTrieNodes(maindb ethdb.Database, stateBloom StateBloom, middleStateRoots map[common.Hash]struct{}, pstart time.Time) (int, common.StorageSize, error) {
	var (
		count  int
		size   common.StorageSize
		logged = time.Now()
		batch  = maindb.NewBatch()
		iter   = maindb.NewIterator(nil, nil)
	)
	defer func() { iter.Release() }()
	for iter.Next() {
		key := iter.Key()

		// All state entries don't belong to specific state and genesis are deleted here
		// - trie node
		// - legacy contract code
		// - new-scheme contract code
		isCode, codeKey := rawdb.IsCodeKey(key)
		if len(key) == common.HashLength || isCode {
			checkKey := key
			if isCode {
				checkKey = codeKey
			}
			if _, exist := middleStateRoots[common.BytesToHash(checkKey)]; exist {
				log.Debug("Forcibly delete the middle state roots", "hash", common.BytesToHash(checkKey))
			} else {
				if ok, err := stateBloom.Contain(checkKey); err != nil {
					return count, size, err
				} else if ok {
					continue
				}
			}
			if err := batch.Delete(key); err != nil {
				return count, size, err
			}
			count += 1
			size += common.StorageSize(len(key) + len(iter.Value()))

			var eta time.Duration // Realistically will never remain uninited
			if done := binary.BigEndian.Uint64(key[:8]); done > 0 {
				var (
					left  = math.MaxUint64 - binary.BigEndian.Uint64(key[:8])
					speed = done/uint64(time.Since(pstart)/time.Millisecond+1) + 1 // +1s to avoid division by zero
				)
				eta = time.Duration(left/speed) * time.Millisecond
			}
			if time.Since(logged) > 8*time.Second {
				log.Info("Pruning state data", "nodes", count, "size", size,
					"elapsed", common.PrettyDuration(time.Since(pstart)), "eta", common.PrettyDuration(eta))
				logged = time.Now()
			}
			// Recreate the iterator after every batch commit in order
			// to allow the underlying compactor to delete the entries.
			if batch.ValueSize() >= ethdb.IdealBatchSize {
				if err := batch.Write(); err != nil {
					return count, size, err
				}
				batch.Reset()

				// key is the live iterator's own buffer: clone it before
				// releasing the iterator that owns it, not after, or the
				// new iterator can start from a buffer the old one has
				// already reused or freed.
				restart := append([]byte(nil), key...)
				iter.Release()
				iter = maindb.NewIterator(nil, restart)
			}
		}
	}
	if batch.ValueSize() > 0 {
		if err := batch.Write(); err != nil {
			return count, size, err
		}
		batch.Reset()
	}
	if err := iter.Error(); err != nil {
		return count, size, err
	}
	return count, size, nil
}

func prune(snaptree *snapshot.Tree, root common.Hash, maindb ethdb.Database, stateBloom StateBloom, middleStateRoots map[common.Hash]struct{}, start time.Time) error {
	pstart := time.Now()
	count, size, err := deleteStaleTrieNodes(maindb, stateBloom, middleStateRoots, pstart)
	if err != nil {
		return err
	}
	log.Info("Pruned state data", "nodes", count, "size", size, "elapsed", common.PrettyDuration(time.Since(pstart)))

	// Secondly, flushing the snapshot journal into the disk. All diff
	// layers upon are dropped silently. Eventually the entire snapshot
	// tree is converted into a single disk layer with the pruning target
	// as the root.
	if _, err := snaptree.Journal(root); err != nil {
		return err
	}

	// Start compactions, will remove the deleted data from the disk immediately.
	// Note for small pruning, the compaction is skipped.
	if count >= rangeCompactionThreshold {
		cstart := time.Now()
		for b := 0x00; b <= 0xf0; b += 0x10 {
			var (
				start = []byte{byte(b)}
				end   = []byte{byte(b + 0x10)}
			)
			if b == 0xf0 {
				end = nil
			}
			log.Info("Compacting database", "range", fmt.Sprintf("%#x-%#x", start, end), "elapsed", common.PrettyDuration(time.Since(cstart)))
			if err := maindb.Compact(start, end); err != nil {
				log.Error("Database compaction failed", "error", err)
				return err
			}
		}
		log.Info("Database compaction finished", "elapsed", common.PrettyDuration(time.Since(cstart)))
	}
	log.Info("State pruning successful", "pruned", size, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

// Prune deletes all historical state nodes except the nodes belonging to the
// head state (and the genesis state, if asked to keep it).
//
// The target must be the head state's own root. Opera runs with zero
// in-memory snapshot diff layers, so the bottom-most layer this used to pick
// when no root was given was always the head state's own disk layer in
// practice; a journal with more than one layer would instead have picked an
// older layer and force-deleted every newer one, HEAD included. Rather than
// rely on there being at most one layer, an explicit root is now required to
// equal the head state, and it is refused otherwise: this package has no way
// to prune to a different target while still guaranteeing HEAD survives.
func (p *Pruner) Prune(root common.Hash) error {
	if root == (common.Hash{}) {
		root = p.root
	}
	if root != p.root {
		return fmt.Errorf("pruning to a root other than the head state (%s) isn't supported", p.root)
	}
	if p.snaptree.Snapshot(root) == nil {
		return errors.New("no usable snapshot is available for the head state")
	}

	// Traverse the target state, re-construct the whole state trie and
	// commit to the given bloom filter.
	start := time.Now()
	inUse := &keySet{StateBloom: p.stateBloom}
	if err := snapshot.GenerateTrie(p.snaptree, root, p.db, inUse); err != nil {
		return err
	}
	// Traverse the genesis, put all genesis state entries into the
	// bloom filter too.
	if err := extractGenesis(p.db, p.genesisRoot, inUse); err != nil {
		return err
	}
	// A key that is missing here would be deleted below.
	if err := inUse.writeError(); err != nil {
		return fmt.Errorf("failed to save the keys of the state to keep: %w", err)
	}
	log.Warn("Deleting old states. If this is interrupted, run prune-state again with the same options before you start the node")
	return prune(p.snaptree, root, p.db, inUse, nil, start)
}

// extractGenesis loads the genesis state and commits all the state entries
// into the given bloomfilter.
func extractGenesis(db ethdb.Database, root common.Hash, stateBloom ethdb.KeyValueWriter) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("the genesis state is incomplete: %w; leave out --prune.genesis=false to continue", err)
		}
	}()
	if root == (common.Hash{}) {
		return nil
	}
	t, err := trie.NewSecure(root, trie.NewDatabase(db))
	if err != nil {
		return err
	}
	accIter := t.NodeIterator(nil)
	for accIter.Next(true) {
		hash := accIter.Hash()

		// Embedded nodes don't have hash.
		if hash != (common.Hash{}) {
			_ = stateBloom.Put(hash.Bytes(), nil)
		}
		// If it's a leaf node, yes we are touching an account,
		// dig into the storage trie further.
		if accIter.Leaf() {
			var acc state.Account
			if err := rlp.DecodeBytes(accIter.LeafBlob(), &acc); err != nil {
				return err
			}
			if acc.Root != types.EmptyRootHash {
				storageTrie, err := trie.NewSecure(acc.Root, trie.NewDatabase(db))
				if err != nil {
					return err
				}
				storageIter := storageTrie.NodeIterator(nil)
				for storageIter.Next(true) {
					hash := storageIter.Hash()
					if hash != (common.Hash{}) {
						_ = stateBloom.Put(hash.Bytes(), nil)
					}
				}
				if storageIter.Error() != nil {
					return storageIter.Error()
				}
			}
			if !bytes.Equal(acc.CodeHash, evmstore.EmptyCode) {
				codeHash := common.BytesToHash(acc.CodeHash)
				// A reference alone doesn't prove the code is still there to
				// preserve: check both schemes directly, the same way the
				// pruning delete loop below recognizes a code key, so a
				// genesis account that already lost its code can't still
				// report a successful prune.
				if len(rawdb.ReadCode(db, codeHash)) == 0 {
					return fmt.Errorf("genesis contract code %s is unavailable", codeHash)
				}
				_ = stateBloom.Put(acc.CodeHash, nil)
			}
		}
	}
	return accIter.Error()
}
