package launcher

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBlockNumberOverflowIsDetected verifies that block numbers exceeding
// idx.Block (uint32) are rejected with an error rather than silently truncated.
func TestBlockNumberOverflowIsDetected(t *testing.T) {
	_, err := parseBlockNumber("4294967296") // 2^32, overflows uint32
	require.Error(t, err)

	n, err := parseBlockNumber("100")
	require.NoError(t, err)
	require.Equal(t, uint32(100), n)

	n, err = parseBlockNumber("0")
	require.NoError(t, err)
	require.Equal(t, uint32(0), n)
}
