//go:build talos113

package gen

import (
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
)

// load reads documents. The loader of the v1.13 machinery has no option to
// skip validation and accepts an empty document of every kind as it is.
func load(src []byte) ([]config.Document, error) {
	p, err := configloader.NewFromBytes(src)
	if err != nil {
		return nil, err
	}
	return p.Documents(), nil
}
