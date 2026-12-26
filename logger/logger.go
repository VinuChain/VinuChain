package logger

import (
	"github.com/ethereum/go-ethereum/log"
)

func init() {
	log.Root().SetHandler(
		log.CallerStackHandler("%v", log.StdoutHandler))
}

// SetLevel sets level filter on log root handler.
// So it should be called last.
func SetLevel(l string) {
	lvl, err := log.LvlFromString(l)
	if err != nil {
		panic(err)
	}

	log.Root().SetHandler(
		log.LvlFilterHandler(
			lvl,
			log.Root().GetHandler()))
}
