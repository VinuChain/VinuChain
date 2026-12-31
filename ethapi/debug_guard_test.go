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
		"getBlockRlp":            func() error { _, err := api.GetBlockRlp(ctx, 0); return err },
		"printBlock":             func() error { _, err := api.PrintBlock(ctx, 0); return err },
		"blocksTransactionTimes": func() error { _, err := api.BlocksTransactionTimes(ctx, 0, 10); return err },
	} {
		require.ErrorContains(t, call(), "debug_"+name+" "+disabledByServer)
	}
}
