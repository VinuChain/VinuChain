package fileshash

import (
	"bytes"
	"io"
	"math"
	"testing"

	"github.com/Fantom-foundation/lachesis-base/common/bigendian"
	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/stretchr/testify/require"
)

func TestMemUsageOf(t *testing.T) {
	const pieceSize = 4096
	for name, tt := range map[string]struct {
		hashesNum uint64
		expected  uint64
	}{
		"no hashes":            {0, pieceSize},
		"one hash":             {1, pieceSize + 128},
		"largest hashes count": {math.MaxUint32, pieceSize + math.MaxUint32*128},
		"too many hashes":      {math.MaxUint32 + 1, math.MaxUint64},
		"would overflow":       {math.MaxUint64, math.MaxUint64},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tt.expected, memUsageOf(pieceSize, tt.hashesNum))
		})
	}
}

func TestReaderTruncatedHashes(t *testing.T) {
	const pieceSize = 4096
	header := append(bigendian.Uint32ToBytes(pieceSize), bigendian.Uint64ToBytes(3*pieceSize)...)

	// the header announces 3 piece hashes, but the file ends before, right after, or inside a hash
	for _, hashBytes := range []int{0, 32, 48} {
		file := append(append([]byte{}, header...), make([]byte, hashBytes)...)
		reader := WrapReader(bytes.NewReader(file), math.MaxUint64, hash.Hash{})
		n, err := reader.Read(make([]byte, 1))
		require.Zero(t, n)
		require.EqualError(t, err, ErrInit.Error()+": "+io.EOF.Error())
	}
}
