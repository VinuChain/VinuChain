package ethapi

import (
	"context"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

func newExtRPCGuardedAPI(t *testing.T) *PrivateAccountAPI {
	return NewPrivateAccountAPI(newAccountBackend(t, true, false), new(AddrLocker))
}

func newAccountBackend(t *testing.T, extRPC, insecureUnlock bool, wallets ...accounts.Backend) *stubBackend {
	am := accounts.NewManager(&accounts.Config{InsecureUnlockAllowed: insecureUnlock}, wallets...)
	t.Cleanup(func() { _ = am.Close() })
	return &stubBackend{extRPC: extRPC, am: am}
}

func TestImportRawKey_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI(t)
	_, err := api.ImportRawKey("deadbeef", "password")
	if err == nil {
		t.Fatal("expected error when ExtRPCEnabled is true")
	}
	if !strings.Contains(err.Error(), disabledByServer) {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func TestOpenWallet_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI(t)
	err := api.OpenWallet("http://example.com", nil)
	if err == nil {
		t.Fatal("expected error when ExtRPCEnabled is true")
	}
	if !strings.Contains(err.Error(), disabledByServer) {
		t.Fatalf("unexpected error message: %s", err.Error())
	}
}

func TestListWallets_EmptyOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI(t)
	wallets := api.ListWallets()
	if wallets == nil {
		t.Fatal("expected non-nil empty slice, got nil")
	}
	if len(wallets) != 0 {
		t.Fatalf("expected empty slice, got %d wallets", len(wallets))
	}
}

func TestAccountCalls_BlockedOnExtRPC(t *testing.T) {
	api := newExtRPCGuardedAPI(t)
	ctx := context.Background()

	_, deriveErr := api.DeriveAccount("http://example.com", "m/0", nil)
	_, newErr := api.NewAccount("password")
	_, initErr := api.InitializeWallet(ctx, "http://example.com")
	for name, err := range map[string]error{
		"deriveAccount":    deriveErr,
		"newAccount":       newErr,
		"initializeWallet": initErr,
		"unpair":           api.Unpair(ctx, "http://example.com", "1234"),
	} {
		if err == nil || !strings.Contains(err.Error(), "personal_"+name+" "+disabledByServer) {
			t.Errorf("%s: unexpected error: %v", name, err)
		}
	}
}

// An account can be locked over the same servers that can unlock it.
func TestLockAccount_SameGuardAsUnlock(t *testing.T) {
	for _, test := range []struct{ external, insecureUnlock, allowed bool }{
		{false, false, true},
		{true, false, false},
		{true, true, true},
	} {
		ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
		account, err := ks.NewAccount("password")
		require.NoError(t, err)
		unlocked := func() bool {
			_, err := ks.SignHash(account, make([]byte, 32))
			return err == nil
		}
		api := NewPrivateAccountAPI(newAccountBackend(t, test.external, test.insecureUnlock, ks), new(AddrLocker))

		forever := uint64(0)
		_, err = api.UnlockAccount(context.Background(), account.Address, "password", &forever)
		require.Equal(t, test.allowed, err == nil)
		require.Equal(t, test.allowed, unlocked())

		require.NoError(t, ks.Unlock(account, "password"))
		locked, err := api.LockAccount(account.Address)
		require.Equal(t, test.allowed, locked)
		require.Equal(t, test.allowed, !unlocked())
		if test.allowed {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, disabledByServer)
		}
	}
}

// The guards look at the settings of the node, so they also apply to calls over
// IPC while an external server is on.
func TestAccountCalls_GuardsApplyToAllServers(t *testing.T) {
	for _, external := range []bool{false, true} {
		server := rpc.NewServer()
		defer server.Stop()
		ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
		account, err := ks.NewAccount("password")
		require.NoError(t, err)
		api := NewPrivateAccountAPI(newAccountBackend(t, external, false, ks), new(AddrLocker))
		require.NoError(t, server.RegisterName("personal", api))
		client := rpc.DialInProc(server)
		defer client.Close()

		// eth_accounts has the same addresses, so this one isn't guarded
		var listed []common.Address
		require.NoError(t, client.Call(&listed, "personal_listAccounts"))
		require.Equal(t, []common.Address{account.Address}, listed)

		created := client.Call(nil, "personal_newAccount", "password")
		locked := client.Call(nil, "personal_lockAccount", account.Address)
		if external {
			require.ErrorContains(t, created, disabledByServer)
			require.ErrorContains(t, locked, disabledByServer)
		} else {
			require.NoError(t, created)
			require.NoError(t, locked)
		}
	}
}
