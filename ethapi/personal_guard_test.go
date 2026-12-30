package ethapi

import (
	"context"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/common"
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
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	account, err := ks.NewAccount("password")
	require.NoError(t, err)

	external := NewPrivateAccountAPI(newAccountBackend(t, true, false, ks), new(AddrLocker))
	require.Equal(t, []RawWallet{}, external.ListWallets())

	internal := NewPrivateAccountAPI(newAccountBackend(t, false, false, ks), new(AddrLocker))
	wallets := internal.ListWallets()
	require.Len(t, wallets, 1)
	require.Equal(t, []accounts.Account{account}, wallets[0].Accounts)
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

func TestNewAccount_AllowedWithoutServer(t *testing.T) {
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	api := NewPrivateAccountAPI(newAccountBackend(t, false, false, ks), new(AddrLocker))
	address, err := api.NewAccount("password")
	require.NoError(t, err)
	require.True(t, ks.HasAddress(address))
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

// eth_accounts has the same addresses, so this call isn't guarded.
func TestListAccounts_NotGuarded(t *testing.T) {
	ks := keystore.NewKeyStore(t.TempDir(), keystore.LightScryptN, keystore.LightScryptP)
	account, err := ks.NewAccount("password")
	require.NoError(t, err)
	api := NewPrivateAccountAPI(newAccountBackend(t, true, false, ks), new(AddrLocker))
	require.Equal(t, []common.Address{account.Address}, api.ListAccounts())
}
