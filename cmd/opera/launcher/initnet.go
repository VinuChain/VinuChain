package launcher

import (
	"crypto/ecdsa"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/Fantom-foundation/go-opera/gossip/emitter"
	"github.com/Fantom-foundation/go-opera/integration/makefakegenesis"
	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/genesis/gpos"
	futils "github.com/Fantom-foundation/go-opera/utils"
	"github.com/Fantom-foundation/go-opera/valkeystore"
	"github.com/Fantom-foundation/go-opera/valkeystore/encryption"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/ethereum/go-ethereum/cmd/utils"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/log"
	cli "gopkg.in/urfave/cli.v1"
)

// InitNetCommand creates a new network with its validator keys and genesis.
var InitNetCommand = cli.Command{
	Name:     "network",
	Usage:    "network command [command options] [arguments...]",
	Category: "network COMMANDS",

	Subcommands: []cli.Command{
		{
			Name:      "new",
			Usage:     "Create a new network",
			Action:    utils.MigrateFlags(newVinuChainNetwork),
			ArgsUsage: "network new <val_num> [flags]",
			Flags: []cli.Flag{
				DataDirFlag,
				utils.KeyStoreDirFlag,
				utils.PasswordFileFlag,
				ValidatorsFileFlag,
				NetworkMainnetFlag,
			},
			Description: `
opera network new
`,
		},
	},
}

func getValidatorsNum(ctx *cli.Context) (idx.Validator, error) {
	if ctx.NArg() != 1 {
		return 0, errors.New("use <val_num> format")
	}
	num, err := strconv.ParseUint(ctx.Args().First(), 10, 32)
	if err != nil {
		return 0, err
	}
	if num == 0 {
		return 0, errors.New("validator count must be at least 1")
	}
	return idx.Validator(num), nil
}

// ValidatorCreate creates a new validator key in the keystore defined by the CLI flags.
func ValidatorCreate(ctx *cli.Context, valId int) (*gpos.Validator, error) {
	cfg := makeAllConfigs(ctx)
	utils.SetNodeConfig(ctx, &cfg.Node)

	password := getPassPhrase("Your new validator key is locked with a password. Please give a password. Do not forget this password.", true, 0, utils.MakePasswordList(ctx))

	privateKeyECDSA, err := ecdsa.GenerateKey(crypto.S256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to create account: %w", err)
	}
	defer (&encryption.PrivateKey{Decoded: privateKeyECDSA}).Zero()
	addr := crypto.PubkeyToAddress(privateKeyECDSA.PublicKey)

	fmt.Println("Account address: ", addr.String())

	stack := makeConfigNode(ctx, &cfg.Node)
	defer func() { _ = stack.Close() }()
	coinbase, err := storeValidatorAccount(stack.AccountManager(), privateKeyECDSA, password)
	if err != nil {
		return nil, fmt.Errorf("failed to lock account: %w", err)
	}
	fmt.Println("Unlocked validator account", "address", coinbase.Address.Hex())

	valKeystore := valkeystore.NewDefaultFileRawKeystore(path.Join(getValKeystoreDir(cfg.Node), "validator"))
	publicKey, err := storeValidatorKey(valKeystore, privateKeyECDSA, password)
	if err != nil {
		return nil, err
	}

	fmt.Printf("\nYour new key was generated\n\n")
	fmt.Printf("Validator ID:                %d\n", valId)
	fmt.Printf("Public key:                  %s\n", publicKey.String())
	fmt.Printf("Path of the secret key file: %s\n\n", valKeystore.PathOf(publicKey))

	return &gpos.Validator{
		ID:           idx.ValidatorID(valId),
		Address:      addr,
		PubKey:       publicKey,
		CreationTime: makefakegenesis.FakeGenesisTime,
	}, nil
}

func newVinuChainNetwork(ctx *cli.Context) error {
	num, err := getValidatorsNum(ctx)
	if err != nil {
		return err
	}
	validators := make([]gpos.Validator, 0, num)

	origDatadir := ctx.GlobalString(DataDirFlag.Name)
	for i := 1; i <= int(num); i++ {
		if err := ctx.GlobalSet(DataDirFlag.Name, fmt.Sprintf("%s%d", origDatadir, i)); err != nil {
			return err
		}
		val, err := ValidatorCreate(ctx, i)
		if err != nil {
			return err
		}
		validators = append(validators, *val)
		if err := ctx.GlobalSet(DataDirFlag.Name, origDatadir); err != nil {
			return err
		}
	}

	epoch := idx.Epoch(2)
	block := idx.Block(1)

	netrules := opera.VinuChainTestNetRules()
	if ctx.GlobalBool(NetworkMainnetFlag.Name) {
		netrules = opera.VinuChainMainNetRules()
		fmt.Println("Used mainnet rules")
	}

	genesisStore := makefakegenesis.VinuChainTestGenesisStoreWithRulesAndStart(futils.ToVC(200000000), futils.ToVC(1000000), netrules, epoch, block, validators)
	defer func() { _ = genesisStore.Close() }()

	if ctx.GlobalIsSet(ValidatorsFileFlag.Name) {
		if err := saveValidators(ctx.GlobalString(ValidatorsFileFlag.Name), validators); err != nil {
			return err
		}
	}

	for _, val := range validators {
		if err := ctx.GlobalSet(DataDirFlag.Name, fmt.Sprintf("%s%d", origDatadir, val.ID)); err != nil {
			return err
		}
		tmpCfg := makeAllConfigs(ctx)

		tmpCfg.Emitter.Validator = emitter.ValidatorConfig{
			ID:     val.ID,
			PubKey: val.PubKey,
		}

		log.Debug("creating node", "validator", val.ID)
		node, _, nodeCloser := makeNodeFromGenesis(ctx, tmpCfg, genesisStore)

		fmt.Printf("Node %s created (validator %d)\n", node.Config().P2P.ListenAddr, val.ID)
		_ = node.Close()
		node.Wait()
		nodeCloser()
	}

	return nil
}

// saveValidators writes the public keys to the file, one per line.
func saveValidators(file string, validators []gpos.Validator) error {
	keys := make([]string, len(validators))
	for i, val := range validators {
		keys[i] = val.PubKey.String()
	}
	return os.WriteFile(file, []byte(strings.Join(keys, "\n")), 0600)
}
