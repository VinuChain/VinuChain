package launcher

import (
	"crypto/ecdsa"
	"fmt"
	"os"
	"strings"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/keystore"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/node"
	cli "gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/go-opera/inter/validatorpk"
	"github.com/Fantom-foundation/go-opera/valkeystore"
	"github.com/Fantom-foundation/go-opera/valkeystore/encryption"
)

// fakePassword protects the fake validator's keys (--fakenet).
const fakePassword = "fakepassword"

func addFakeValidatorKey(_ *cli.Context, key *ecdsa.PrivateKey, pubkey validatorpk.PubKey, valKeystore valkeystore.RawKeystoreI) {
	// add fake validator key
	if key != nil && !valKeystore.Has(pubkey) {
		err := valKeystore.Add(pubkey, crypto.FromECDSA(key), fakePassword)
		if err != nil {
			utils.Fatalf("Failed to add fake validator key: %v", err)
		}
	}
}

// storeValidatorKey adds a new key to the keystore and checks that it can be
// read back. It clears every copy it used, including the given key, so the
// caller must not use the key afterwards.
func storeValidatorKey(valKeystore valkeystore.RawKeystoreI, key *ecdsa.PrivateKey, password string) (validatorpk.PubKey, error) {
	pubkey := validatorpk.PubKey{
		Raw:  crypto.FromECDSAPub(&key.PublicKey),
		Type: validatorpk.Types.Secp256k1,
	}
	plain := &encryption.PrivateKey{
		Type:    pubkey.Type,
		Bytes:   crypto.FromECDSA(key),
		Decoded: key,
	}
	defer plain.Zero()

	if err := valKeystore.Add(pubkey, plain.Bytes, password); err != nil {
		return validatorpk.PubKey{}, fmt.Errorf("failed to create account: %w", err)
	}
	readBack, err := valKeystore.Get(pubkey, password)
	if err != nil {
		return validatorpk.PubKey{}, fmt.Errorf("failed to decrypt the account: %w", err)
	}
	readBack.Zero()
	return pubkey, nil
}

// storeValidatorAccount adds the key to the account keystore and unlocks it once
// to check the password. It leaves the account locked, because an unlocked one
// keeps a decoded copy of the key until the process exits.
func storeValidatorAccount(am *accounts.Manager, key *ecdsa.PrivateKey, password string) (accounts.Account, error) {
	acct := integration.SetAccountKey(am, key, password)
	ks := am.Backends(keystore.KeyStoreType)[0].(*keystore.KeyStore)
	return acct, ks.Lock(acct.Address)
}

func getValKeystoreDir(cfg node.Config) string {
	_, _, keydir, err := cfg.AccountConfig()
	if err != nil {
		utils.Fatalf("Failed to setup account config: %v", err)
	}
	return keydir
}

// makeValidatorPasswordList reads password lines from the file specified by the global --validator.password flag.
func makeValidatorPasswordList(ctx *cli.Context) []string {
	if path := ctx.GlobalString(validatorPasswordFlag.Name); path != "" {
		text, err := os.ReadFile(path)
		if err != nil {
			utils.Fatalf("Failed to read password file: %v", err)
		}
		lines := strings.Split(string(text), "\n")
		// Sanitise DOS line endings.
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], "\r")
		}
		return lines
	}
	if ctx.GlobalIsSet(FakeNetFlag.Name) {
		return []string{fakePassword}
	}
	return nil
}

func unlockValidatorKey(ctx *cli.Context, pubKey validatorpk.PubKey, valKeystore valkeystore.KeystoreI) error {
	if !valKeystore.Has(pubKey) {
		return valkeystore.ErrNotFound
	}
	var err error
	for trials := 0; trials < 3; trials++ {
		prompt := fmt.Sprintf("Unlocking validator key %s | Attempt %d/%d", pubKey.String(), trials+1, 3)
		password := getPassPhrase(prompt, false, 0, makeValidatorPasswordList(ctx))
		err = valKeystore.Unlock(pubKey, password)
		if err == nil {
			log.Info("Unlocked validator key", "pubkey", pubKey.String())
			return nil
		}
		if err.Error() != "could not decrypt key with given password" {
			return err
		}
	}
	// All trials expended to unlock account, bail out
	return err
}
