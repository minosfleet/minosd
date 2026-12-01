//go:build !talos113

package gen

import (
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
)

// load reads documents without validating them: an empty document of a kind
// is not a valid configuration.
func load(src []byte) ([]config.Document, error) {
	p, err := configloader.NewFromBytes(src, configloader.WithNoValidation())
	if err != nil {
		return nil, err
	}
	return p.Documents(), nil
}
