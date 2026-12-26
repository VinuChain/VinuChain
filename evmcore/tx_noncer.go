// Copyright 2019 The go-ethereum Authors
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

package evmcore

import (
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/state"
)

// txNoncer is a tiny virtual state database to manage the executable nonces of
// accounts in the pool, falling back to reading from a real state database if
// an account is unknown.
type txNoncer struct {
	fallback *state.StateDB
	reopen   func() (*state.StateDB, error) // opens the fallback state again
	nonces   map[common.Address]uint64
	lock     sync.Mutex
}

// newTxNoncer creates a new virtual state database to track the pool nonces.
// reopen must return a new instance of the same state. statedb is nil if the
// state could not be opened yet.
func newTxNoncer(statedb *state.StateDB, reopen func() (*state.StateDB, error)) *txNoncer {
	if statedb != nil {
		statedb = statedb.Copy()
	}
	return &txNoncer{
		fallback: statedb,
		reopen:   reopen,
		nonces:   make(map[common.Address]uint64),
	}
}

// get returns the current nonce of an account, falling back to a real state
// database if the account is unknown.
func (txn *txNoncer) get(addr common.Address) (uint64, error) {
	// We use mutex for get operation is the underlying
	// state will mutate db even for read access.
	txn.lock.Lock()
	defer txn.lock.Unlock()

	return txn.load(addr)
}

// load returns the current nonce of an account and remembers it. A failed read
// is not remembered. The lock must be held.
func (txn *txNoncer) load(addr common.Address) (uint64, error) {
	if nonce, ok := txn.nonces[addr]; ok {
		return nonce, nil
	}
	statedb, err := usableState(txn.fallback, txn.reopen)
	if err != nil {
		return 0, err
	}
	txn.fallback = statedb

	nonce := statedb.GetNonce(addr)
	if err := statedb.Error(); err != nil {
		return 0, err
	}
	txn.nonces[addr] = nonce
	return nonce, nil
}

// usableState returns statedb, or opens the state again if there is none or a
// read from statedb has failed: a state keeps its first error forever.
func usableState(statedb *state.StateDB, reopen func() (*state.StateDB, error)) (*state.StateDB, error) {
	if statedb != nil && statedb.Error() == nil {
		return statedb, nil
	}
	return reopen()
}

// set inserts a new virtual nonce into the virtual state database to be returned
// whenever the pool requests it instead of reaching into the real state database.
func (txn *txNoncer) set(addr common.Address, nonce uint64) {
	txn.lock.Lock()
	defer txn.lock.Unlock()

	txn.nonces[addr] = nonce
}

// setIfLower updates a new virtual nonce into the virtual state database if the
// the new one is lower. If the current one cannot be read, it stays unknown.
func (txn *txNoncer) setIfLower(addr common.Address, nonce uint64) {
	txn.lock.Lock()
	defer txn.lock.Unlock()

	if current, err := txn.load(addr); err != nil || current <= nonce {
		return
	}
	txn.nonces[addr] = nonce
}
