package ethapi

import (
	"context"
	"strings"
	"testing"
)

func newExtRPCGuardedAPI() *PrivateAccountAPI {
	return NewPrivateAccountAPI(&stubBackend{extRPC: true}, new(AddrLocker))
}

func TestImportRawKey_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI()
	_, err := api.ImportRawKey("deadbeef", "password")
	if err == nil {
		t.Fatal("expected error when ExtRPCEnabled is true")
	}
	if !strings.Contains(err.Error(), "not available over external RPC") {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func TestOpenWallet_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI()
	err := api.OpenWallet("http://example.com", nil)
	if err == nil {
		t.Fatal("expected error when ExtRPCEnabled is true")
	}
	if !strings.Contains(err.Error(), "not available over external RPC") {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func TestListWallets_EmptyOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI()
	wallets := api.ListWallets()
	if wallets == nil {
		t.Fatal("expected non-nil empty slice, got nil")
	}
	if len(wallets) != 0 {
		t.Fatalf("expected empty slice, got %d wallets", len(wallets))
	}
}

func TestAccountCalls_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI()
	ctx := context.Background()

	if accounts := api.ListAccounts(); accounts == nil || len(accounts) != 0 {
		t.Fatalf("expected non-nil empty slice, got %v", accounts)
	}
	_, deriveErr := api.DeriveAccount("http://example.com", "m/0", nil)
	_, newErr := api.NewAccount("password")
	_, initErr := api.InitializeWallet(ctx, "http://example.com")
	for name, err := range map[string]error{
		"deriveAccount":    deriveErr,
		"newAccount":       newErr,
		"initializeWallet": initErr,
		"unpair":           api.Unpair(ctx, "http://example.com", "1234"),
	} {
		if err == nil || !strings.Contains(err.Error(), "personal_"+name+" is not available over external RPC") {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}
