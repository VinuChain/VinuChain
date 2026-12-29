package launcher

import (
	"testing"

	"github.com/Fantom-foundation/go-opera/opera"
	"github.com/Fantom-foundation/go-opera/opera/contracts/sfc"
)

// init refuses to start a build that has an invalid SFC patch bytecode, or
// that enables PaybackV2 on a network without recording its contract address.
// Otherwise the node would run and only fail at the activation block.
//
// Tests skip the checks, so a placeholder on a development branch does not
// break every test that imports this package.
func init() {
	if testing.Testing() {
		return
	}
	sfc.EnforcePatch4StartupCheck()
	sfc.EnforcePatch5StartupCheck()
	sfc.EnforcePatch6StartupCheck()
	sfc.EnforcePatch7StartupCheck()
	sfc.EnforcePatch8StartupCheck()
	sfc.EnforcePatch9StartupCheck()
	sfc.EnforcePatch10StartupCheck()
	opera.EnforcePaybackV2StartupCheck()
}
