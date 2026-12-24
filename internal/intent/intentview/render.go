package intentview

import (
	"errors"
)

// MaxRenderedFields bounds a rendering's fields, as the contract does.
const MaxRenderedFields = 10000

// ErrRenderTooLarge says that a rendering holds more fields than the
// contract answers.
var ErrRenderTooLarge = errors.New("intentview: the rendering holds more fields than are answered")
