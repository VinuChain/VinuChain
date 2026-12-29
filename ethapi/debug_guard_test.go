package ethapi

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublicDebugAPIRejectsExternalRPC(t *testing.T) {
	ctx := context.Background()
	api := NewPublicDebugAPI(&stubBackend{extRPC: true})
	for name, call := range map[string]func() error{
		"GetBlockRlp":            func() error { _, err := api.GetBlockRlp(ctx, 0); return err },
		"PrintBlock":             func() error { _, err := api.PrintBlock(ctx, 0); return err },
		"BlocksTransactionTimes": func() error { _, err := api.BlocksTransactionTimes(ctx, 0, 10); return err },
	} {
		require.ErrorContains(t, call(), "debug method not available over external RPC", name)
	}
}
