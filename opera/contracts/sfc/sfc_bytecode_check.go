package sfc

import (
	"crypto/sha256"
	"fmt"

	"github.com/ethereum/go-ethereum/log"
)

// patchDigests pins the exact bytecode that the SfcV2Patch upgrades install, as the
// SHA-256 of the decoded bytes. Patches 1 to 3 all install the bytecode in row 3.
// Add a row together with each new patch.
var patchDigests = []struct {
	patch  int
	code   func() []byte
	sha256 string
}{
	{3, GetContractBin, "5b00d6538c5acf64913e1e15961067e11c2eab3309b8361371ede567b6ffcda8"},
	{4, GetPatch4ContractBin, "32bffd90c8c1d4ca96fcb0e582558e5655b59757836c588ef13d02366cbfba68"},
	{5, GetPatch5ContractBin, "8276a8f3854e4c5a0aa6e23f511ae9028d0074ecec2f4c1368713ab877e640e1"},
	{6, GetPatch6ContractBin, "31bd08725b430ebb832af070927fd900c4371dbbb6aab483e22abed9add6462b"},
	{7, GetPatch7ContractBin, "2278d14607659004d78acb31ca5ebcd9119b31571d16bb42361b5423d4586219"},
	{8, GetPatch8ContractBin, "0e6fd265ec21b15998c6d582e5b8cb9467e7ce954242bc346bc7b103a78ee164"},
	{9, GetPatch9ContractBin, "b25a749fe4fa4191bafc2f48d62f046176e1c9ba8fb914fa4a6f81651c4344af"},
	{10, GetPatch10ContractBin, "134a508b13d46647052b64f8d6691f0b939d2afaa0fa400882c6653a40a77887"},
}

// EnforcePatchStartupCheck stops the node if the bytecode of a patch is not the pinned
// one. A node that installs other bytecode no longer agrees with the network.
func EnforcePatchStartupCheck() {
	for _, p := range patchDigests {
		if err := checkDigest(p.code(), p.sha256); err != nil {
			log.Crit("The SFC bytecode of this build is wrong, so the node can't start", "patch", p.patch, "err", err)
		}
	}
}

func checkDigest(code []byte, want string) error {
	if got := fmt.Sprintf("%x", sha256.Sum256(code)); got != want {
		return fmt.Errorf("SHA-256 is %s, expected %s", got, want)
	}
	return nil
}
