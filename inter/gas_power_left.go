package inter

import "fmt"

const (
	ShortTermGas    = 0
	LongTermGas     = 1
	GasPowerConfigs = 2
)

// GasPowerLeft is long-term gas power left and short-term gas power left
type GasPowerLeft struct {
	Gas [GasPowerConfigs]uint64
}

// Min returns minimum within long-term gas power left and short-term gas power left
func (g GasPowerLeft) Min() uint64 {
	min := g.Gas[0]
	for _, gas := range g.Gas {
		if min > gas {
			min = gas
		}
	}
	return min
}

// Max returns maximum within long-term gas power left and short-term gas power left
func (g GasPowerLeft) Max() uint64 {
	max := g.Gas[0]
	for _, gas := range g.Gas {
		if max < gas {
			max = gas
		}
	}
	return max
}

// Sub subtracts from all gas power lefts
func (g GasPowerLeft) Sub(diff uint64) GasPowerLeft {
	cp := g
	for i := range cp.Gas {
		if cp.Gas[i] < diff {
			cp.Gas[i] = 0
		} else {
			cp.Gas[i] -= diff
		}
	}
	return cp
}

// String returns string representation.
func (g GasPowerLeft) String() string {
	return fmt.Sprintf("{short=%d, long=%d}", g.Gas[ShortTermGas], g.Gas[LongTermGas])
}
