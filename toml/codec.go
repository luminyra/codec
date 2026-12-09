package toml

import "github.com/luminyra/codec/internal/format"

// Codec reads and writes TOML configuration documents.
var Codec = format.New("application/toml", Marshal, Unmarshal)
