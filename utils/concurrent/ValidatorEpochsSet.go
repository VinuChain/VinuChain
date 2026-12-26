package concurrent

import (
	"sync"

	"github.com/Fantom-foundation/lachesis-base/inter/idx"
)

type ValidatorEpochsSet struct {
	sync.RWMutex
	// Val is the underlying map. Callers MUST hold Lock()/RLock() before accessing.
	Val map[idx.ValidatorID]idx.Epoch
}

func WrapValidatorEpochsSet(v map[idx.ValidatorID]idx.Epoch) *ValidatorEpochsSet {
	return &ValidatorEpochsSet{
		RWMutex: sync.RWMutex{},
		Val:     v,
	}
}
