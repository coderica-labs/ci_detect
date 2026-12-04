package cidetect

import (
	"bytes"
	_ "embed"
	"sync"
)

//go:embed catalogue.yaml
var builtinRules []byte

var loadBuiltin = sync.OnceValues(func() (*Catalogue, error) {
	return Load(bytes.NewReader(builtinRules))
})

// Builtin returns the bundled catalogue. Callers can share it across scans.
func Builtin() (*Catalogue, error) {
	return loadBuiltin()
}
