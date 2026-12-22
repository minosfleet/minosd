// Package api holds the API's contract: the TypeSpec sources, and the
// OpenAPI document they give, which the hub serves and holds every request
// to.
package api

import _ "embed"

// OpenAPI is openapi.yaml as committed.
//
//go:embed openapi.yaml
var OpenAPI []byte
