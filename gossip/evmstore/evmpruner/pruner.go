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

	// snapshotsCount is the number of diff layers retrieved when selecting the
	// prune target. Upstream go-ethereum uses 128 (one layer per block, covering
	// the full in-memory diff layer window). Using a smaller value leaves
	// intermediate snapshot roots untracked in middleRoots, which can cause
	// dangling trie nodes to survive pruning.
	snapshotsCount = 128
)

// rangeCompactionThreshold is the minimal deleted entry number for
// triggering range compaction. It's a quite arbitrary number but just
// to avoid triggering range compaction because of small deletion.
var rangeCompactionThreshold = 100000

// ErrGenesisIncomplete is returned if the genesis state should be kept, but a
// part of it can't be found.
var ErrGenesisIncomplete = errors.New("can't keep the genesis state, because a part of it is missing or can't be read. " +
	"Nothing was deleted. Running prune-state without --prune.genesis=false keeps only the head state and " +
	"permanently deletes what is left of the genesis state. To keep it, restore a backup of the datadir")

// ErrKeysNotRecorded is returned if a key of a state to keep couldn't be saved.
var ErrKeysNotRecorded = errors.New("couldn't record every key of the state to keep, so nothing was deleted. " +
	"Free disk space or fix the cause, then run prune-state again with the same options")

// ErrPartlyPruned is returned if the prune failed after it started to delete.
var ErrPartlyPruned = errors.New("the prune stopped after it started to delete")

// leveldbFile matches the files that LevelDB keeps in a database folder.
var leveldbFile = regexp.MustCompile(`^(CURRENT(\.bak|\.[0-9]+)?|LOCK|LOG(\.old)?|MANIFEST-[0-9]+|[0-9]+\.(ldb|log|sst|tmp))$`)

// oldBloomFile matches the files in which earlier releases saved the bloom filter.
var oldBloomFile = regexp.MustCompile(`^statebloom\.(0x)?[0-9a-fA-F]{64}\.bf\.gz(\.tmp)?$`)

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

func NewProbabilisticSet(bloomSize uint64) (StateBloom, error) {
	// Sanitize the bloom filter size if it's too small.
	if bloomSize < 256 {
		log.Warn("Sanitizing bloomfilter size", "provided(MB)", bloomSize, "updated(MB)", 256)
		bloomSize = 256
	}
	return newStateBloomWithSize(bloomSize)
}

// RemoveUnfinished removes the files that prune-state made in the folder: the
// keys of an exact set and the bloom filter files of earlier releases. Other
// commands use the folder too, so everything else stays. After an interrupted
// prune the next one builds its set of keys again, which is safe, because a
// prune only deletes what the head state doesn't need.
func RemoveUnfinished(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case name == ExactSetName && entry.IsDir():
			err = removeExactSet(filepath.Join(dir, name))
		case oldBloomFile.MatchString(name) && entry.Type().IsRegular():
			log.Info("Removing the keys of a prune", "name", name)
			err = os.Remove(filepath.Join(dir, name))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// removeExactSet removes the folder of an exact set, unless it holds something
// that LevelDB didn't make.
func removeExactSet(dir string) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, file := range files {
		if !file.Type().IsRegular() || !leveldbFile.MatchString(file.Name()) {
			return fmt.Errorf("%s holds %q, which prune-state didn't make. Move it away", dir, file.Name())
		}
	}
	log.Info("Removing the keys of a prune", "name", filepath.Base(dir))
	for _, file := range files {
		if err := os.Remove(filepath.Join(dir, file.Name())); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// keySet remembers the first key that couldn't be saved. The code that walks a
// state ignores such errors.
type keySet struct {
	StateBloom
	mu  sync.Mutex
	err error
}

func (s *keySet) Put(key, value []byte) error {
	if err := s.StateBloom.Put(key, value); err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.err == nil {
			s.err = err
		}
	}
	return nil
}

func (s *keySet) writeError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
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

func prune(snaptree *snapshot.Tree, root common.Hash, maindb ethdb.Database, stateBloom StateBloom, middleStateRoots map[common.Hash]struct{}, start time.Time) error {
	count, size, written, err := deleteStale(maindb, stateBloom, middleStateRoots)
	if err == nil {
		err = finishPrune(snaptree, root, maindb, count)
	}
	if err != nil {
		if written {
			return fmt.Errorf("%w (%w)", ErrPartlyPruned, err)
		}
		return err
	}
	log.Info("State pruning successful", "pruned", size, "elapsed", common.PrettyDuration(time.Since(start)))
	return nil
}

// deleteStale deletes the state entries that aren't in the set. written says
// that it started to delete, also if it then failed. It is a function of its own
// so that the iterator is released before compaction: an open one keeps the old
// table files on disk.
func deleteStale(maindb ethdb.Database, stateBloom StateBloom, middleStateRoots map[common.Hash]struct{}) (count int, size common.StorageSize, written bool, err error) {
	// Delete all stale trie nodes in the disk. With the help of state bloom
	// the trie nodes(and codes) belong to the active state will be filtered
	// out. A very small part of stale tries will also be filtered because of
	// the false-positive rate of bloom filter. But the assumption is held here
	// that the false-positive is low enough(~0.05%). The probablity of the
	// dangling node is the state root is super low. So the dangling nodes in
	// theory will never ever be visited again.
	var (
		pstart = time.Now()
		logged = time.Now()
		batch  = maindb.NewBatch()
		iter   = maindb.NewIterator(nil, nil)
	)
	defer func() { iter.Release() }() // the loop replaces the iterator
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
					return count, size, written, err
				} else if ok {
					continue
				}
			}
			count += 1
			size += common.StorageSize(len(key) + len(iter.Value()))
			if err := batch.Delete(key); err != nil {
				return count, size, written, err
			}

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
				written = true
				if err := batch.Write(); err != nil {
					return count, size, written, err
				}
				batch.Reset()

				iter.Release()
				iter = maindb.NewIterator(nil, key)
			}
		}
	}
	// An iterator that fails just ends, so the prune would look complete.
	if err := iter.Error(); err != nil {
		return count, size, written, fmt.Errorf("failed to read the database: %w", err)
	}
	if batch.ValueSize() > 0 {
		written = true
		if err := batch.Write(); err != nil {
			return count, size, written, err
		}
		batch.Reset()
	}
	log.Info("Pruned state data", "nodes", count, "size", size, "elapsed", common.PrettyDuration(time.Since(pstart)))
	return count, size, written, nil
}

// finishPrune writes the snapshot journal and compacts the database.
func finishPrune(snaptree *snapshot.Tree, root common.Hash, maindb ethdb.Database, count int) error {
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
	return nil
}

// Prune deletes all historical state nodes except the nodes belong to the
// specified state version. If user doesn't specify the state version, use
// the bottom-most snapshot diff layer as the target. This node keeps no diff
// layers, so that is the head state.
func (p *Pruner) Prune(root common.Hash) error {
	// If the target state root is not specified, use the bottom-most layer.
	var layers []snapshot.Snapshot
	if root == (common.Hash{}) {
		layers = p.snaptree.Snapshots(p.root, snapshotsCount, false)
		if len(layers) <= 0 {
			// Reject if the accumulated diff layers are less than 128. It
			// means in most of normal cases, there is no associated state
			// with bottom-most diff layer.
			return fmt.Errorf("snapshot not old enough yet: need %d more blocks", snapshotsCount)
		}
		// Use the bottom-most diff layer as the target
		root = layers[len(layers)-1].Root()
	}

	// All the state roots of the middle layer should be forcibly pruned,
	// otherwise the dangling state will be left.
	middleRoots := make(map[common.Hash]struct{})
	for _, layer := range layers {
		if layer.Root() == root {
			break
		}
		middleRoots[layer.Root()] = struct{}{}
	}
	// Without the target state on disk, the older states must stay.
	if root != types.EmptyRootHash {
		if has, err := p.db.Has(root.Bytes()); err != nil {
			return err
		} else if !has {
			return fmt.Errorf("state %x is not in the database, nothing was deleted", root)
		}
	}
	start := time.Now()
	keys := &keySet{StateBloom: p.stateBloom}
	// Traverse the genesis first, because it is quick to find that a part of it
	// is missing, and put all genesis state entries into the set.
	if err := extractGenesis(p.db, p.genesisRoot, keys); err != nil {
		return fmt.Errorf("%w (%w)", ErrGenesisIncomplete, err)
	}
	// Don't walk the whole head state if the prune will be refused anyway.
	if err := keys.writeError(); err != nil {
		return fmt.Errorf("%w (%w)", ErrKeysNotRecorded, err)
	}
	// Traverse the target state, re-construct the whole state trie and
	// commit to the set.
	if err := snapshot.GenerateTrie(p.snaptree, root, p.db, keys); err != nil {
		return err
	}
	if err := keys.writeError(); err != nil {
		return fmt.Errorf("%w (%w)", ErrKeysNotRecorded, err)
	}
	return prune(p.snaptree, root, p.db, keys, middleRoots, start)
}

// extractGenesis loads the genesis state and commits all the state entries
// into the given bloomfilter.
func extractGenesis(db ethdb.Database, root common.Hash, stateBloom ethdb.KeyValueWriter) error {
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
				// A missing trie node stops the iteration, but a missing code doesn't.
				if len(rawdb.ReadCode(db, common.BytesToHash(acc.CodeHash))) == 0 {
					return fmt.Errorf("missing code %x", acc.CodeHash)
				}
				_ = stateBloom.Put(acc.CodeHash, nil)
			}
		}
	}
	return accIter.Error()
}
