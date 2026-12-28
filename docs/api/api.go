// Package api embeds the hand-written OpenAPI: go:embed cannot reach up from internal/.
package api

import _ "embed"

//go:embed openapi.yaml
var OpenAPI []byte
