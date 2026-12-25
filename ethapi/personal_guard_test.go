package ethapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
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

func TestLockAccount_BlockedOnExtRPC(t *testing.T) {
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	account, err := ks.NewAccount("password")
	require.NoError(t, err)
	require.NoError(t, ks.Unlock(account, "password"))
	unlocked := func() bool {
		_, err := ks.SignHash(account, make([]byte, 32))
		return err == nil
	}
	require.True(t, unlocked())

	backend := &stubBackend{extRPC: true}
	backend.wallets = append(backend.wallets, ks)
	require.False(t, NewPrivateAccountAPI(backend, new(AddrLocker)).LockAccount(account.Address))
	require.True(t, unlocked())

	backend.extRPC = false
	require.True(t, NewPrivateAccountAPI(backend, new(AddrLocker)).LockAccount(account.Address))
	require.False(t, unlocked())
}

// The guards look at the settings of the node, so they also apply to calls over
// IPC while an external server is on.
func TestAccountCalls_GuardsApplyToAllServers(t *testing.T) {
	for _, external := range []bool{false, true} {
		server := rpc.NewServer()
		defer server.Stop()
		ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
		backend := &stubBackend{extRPC: external}
		backend.wallets = append(backend.wallets, ks)
		require.NoError(t, server.RegisterName("personal", NewPrivateAccountAPI(backend, new(AddrLocker))))
		client := rpc.DialInProc(server)
		defer client.Close()

		err := client.Call(nil, "personal_newAccount", "password")
		listed := func() int {
			var addrs []common.Address
			require.NoError(t, client.Call(&addrs, "personal_listAccounts"))
			return len(addrs)
		}
		if external {
			require.ErrorContains(t, err, "not available over external RPC")
			_, err = ks.NewAccount("password")
			require.NoError(t, err)
			require.Zero(t, listed())
		} else {
			require.NoError(t, err)
			// the account manager learns about new accounts a little later
			require.Eventually(t, func() bool { return listed() == 1 }, 5*time.Second, 10*time.Millisecond)
		}
	}
}
