package model

import _ "embed"

// include Turn source in the parser fingerprint because scan cache entries encode that shape
//
//go:embed types.go
var Source []byte
